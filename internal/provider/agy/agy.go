// Package agy adapts Google's Antigravity CLI (agy).
//
// agy keeps a list of every conversation in a SQLite database,
//
//	~/.gemini/antigravity-cli/conversation_summaries.db
//
// whose conversation_summaries rows carry, besides the title and workspace, the
// parent_conversation_id and nesting_depth of a subagent and its run state
// (status CASCADE_RUN_STATUS_IDLE | RUNNING | BUSY | CANCELING, not_fully_idle,
// killed). That is what finds subagents and says whether one is working, so the
// idle timeout the transcript-only providers need is not used: the row answers.
//
// Each conversation's transcript is
//
//	~/.gemini/antigravity-cli/brain/<id>/.system_generated/logs/transcript.jsonl
//
// one JSON object per step. Its schema is not documented; what is read here
// (source, type, status, created_at, content, thinking, tool_calls with name and
// args) comes from agy 1.1 transcripts as described by third parties, so every
// field is optional and a line that does not parse is skipped. A subagent is
// shown from its database row even when its transcript says nothing.
package agy

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jthunderbird/hivewire/internal/model"
	"github.com/jthunderbird/hivewire/internal/provider"
	"github.com/jthunderbird/hivewire/internal/tailer"
	_ "modernc.org/sqlite"
)

// Name is the provider identifier used in agent IDs and the UI.
const Name = "agy"

// Provider discovers agy subagents in its conversation database and tails their transcripts.
type Provider struct {
	root  string // ~/.gemini/antigravity-cli
	since time.Time
	every time.Duration // how often the database is read
	last  time.Time

	agents map[string]*agentTail
}

// New returns a provider for the agy data folder root. Subagents whose rows last
// changed before since are indexed as backlog rather than streamed.
func New(root string, since time.Time) *Provider {
	return &Provider{root: root, since: since, every: 2 * time.Second, agents: map[string]*agentTail{}}
}

func (p *Provider) Name() string { return Name }

type agentTail struct {
	agent    model.Agent
	tail     *tailer.Tailer
	finished bool
	dirty    bool
}

// row is one conversation_summaries row.
type row struct {
	id, title, preview, agent, parent, workspaces, status string
	depth                                                 int
	modified                                              time.Time
	notIdle, killed                                       bool
}

func (r row) running() bool {
	s := strings.ToUpper(r.status)
	return !r.killed && (r.notIdle || strings.Contains(s, "RUNNING") || strings.Contains(s, "BUSY") || strings.Contains(s, "CANCELING"))
}

// Poll reads the database (every couple of seconds) for subagents and their state, and
// drains their transcripts.
func (p *Provider) Poll() ([]provider.Update, error) {
	if time.Since(p.last) >= p.every {
		p.last = time.Now()
		rows, err := p.read()
		if err == nil {
			p.apply(rows)
		}
	}
	var updates []provider.Update
	for id, at := range p.agents {
		var events []model.Event
		statusBefore := at.agent.Status
		if !at.agent.Backlog {
			lines, _ := at.tail.Poll()
			for _, l := range lines {
				events = append(events, at.parse(l)...)
			}
			if len(lines) > 0 {
				at.dirty = true
			}
		}
		if ev := provider.Wake(&at.agent, &at.finished, statusBefore, events); ev != nil {
			events = append([]model.Event{*ev}, events...)
			at.dirty = true
		}
		if !at.dirty {
			continue
		}
		at.dirty = false
		at.agent.EventCount += len(events)
		for i := range events {
			events[i].AgentID = id
		}
		updates = append(updates, provider.Update{Agent: at.agent, Events: events})
	}
	return updates, nil
}

// apply admits new subagents and moves each one's status to what its row says.
func (p *Provider) apply(rows []row) {
	for _, r := range rows {
		id := Name + ":" + r.id
		at, ok := p.agents[id]
		if !ok {
			at = p.admit(r)
			p.agents[id] = at
			continue
		}
		if r.title != "" && r.title != at.agent.Title {
			at.agent.Title, at.dirty = provider.FirstLine(r.title, 120), true
		}
		if r.modified.After(at.agent.Updated) {
			at.agent.Updated = r.modified
		}
		switch {
		case r.running() && at.agent.Status != model.StatusLive:
			at.agent.Status, at.finished, at.agent.Backlog, at.agent.DurationMS = model.StatusLive, false, false, 0
			at.dirty = true
		case !r.running() && at.agent.Status == model.StatusLive:
			at.finished = true
			at.agent.Status = model.StatusDone
			if r.killed {
				at.agent.Status = model.StatusError
			}
			if !at.agent.Started.IsZero() {
				at.agent.DurationMS = r.modified.Sub(at.agent.Started).Milliseconds()
			}
			at.dirty = true
		}
	}
}

func (p *Provider) admit(r row) *agentTail {
	path := Transcript(p.root, r.id)
	title := strings.TrimSpace(r.title)
	if title == "" {
		title = r.preview
	}
	at := &agentTail{
		agent: model.Agent{
			ID:       Name + ":" + r.id,
			NativeID: r.id,
			Provider: Name,
			Name:     firstNonEmpty(r.agent, "subagent"),
			Title:    provider.FirstLine(title, 120),
			Prompt:   provider.Clip(r.preview, 4000),
			Depth:    max(r.depth, 1),
			Parent:   r.parent,
			Cwd:      firstWorkspace(r.workspaces),
			Source:   path,
			Started:  r.modified,
			Updated:  r.modified,
			Status:   model.StatusLive,
		},
		tail:  tailer.New(path),
		dirty: true,
	}
	if !r.running() {
		at.finished = true
		at.agent.Status = model.StatusDone
		if r.killed {
			at.agent.Status = model.StatusError
		}
	}
	if r.modified.Before(p.since) {
		// history: indexed, never replayed into a live pane
		at.tail.SeekEnd()
		at.agent.Backlog = true
		at.finished = true
		at.agent.Status = model.StatusDone
	}
	return at
}

// Transcript is where agy keeps conversation id's steps.
func Transcript(root, id string) string {
	return filepath.Join(root, "brain", id, ".system_generated", "logs", "transcript.jsonl")
}

// read lists the subagent rows that changed in the last day, plus any still running.
func (p *Provider) read() ([]row, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	db, err := open(ctx, filepath.Join(p.root, "conversation_summaries.db"))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return queryRows(ctx, db, `WHERE (parent_conversation_id <> '' OR nesting_depth > 0) ORDER BY last_modified_time DESC LIMIT 200`)
}

func queryRows(ctx context.Context, db *sql.DB, where string) ([]row, error) {
	rs, err := db.QueryContext(ctx, `SELECT conversation_id, title, preview, agent_name, parent_conversation_id,
		workspace_uris, status, nesting_depth, CAST(last_modified_time AS TEXT), not_fully_idle, killed
		FROM conversation_summaries `+where)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		var mod string
		var nfi, k any
		if rs.Scan(&r.id, &r.title, &r.preview, &r.agent, &r.parent, &r.workspaces, &r.status, &r.depth, &mod, &nfi, &k) != nil {
			continue
		}
		r.modified, r.notIdle, r.killed = parseTime(mod), truthy(nfi), truthy(k)
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].modified.Before(out[j].modified) })
	return out, rs.Err()
}

func open(ctx context.Context, path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	abs, _ := filepath.Abs(path)
	p := strings.ReplaceAll(abs, `\`, "/")
	if len(p) >= 2 && p[1] == ':' {
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p}
	q := u.Query()
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(1)")
	q.Add("_pragma", "busy_timeout(200)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// ---- transcript ----

// step is one transcript line, every field optional.
type step struct {
	Source    string          `json:"source"`
	Type      string          `json:"type"`
	Status    string          `json:"status"`
	CreatedAt string          `json:"created_at"`
	Content   json.RawMessage `json:"content"`
	Thinking  string          `json:"thinking"`
	ToolCalls []struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"tool_calls"`
	Model string `json:"model"`
}

// parse turns one transcript step into stream events.
func (at *agentTail) parse(line []byte) []model.Event {
	var s step
	if json.Unmarshal(line, &s) != nil {
		return nil
	}
	ts := time.Now()
	if t := parseTime(s.CreatedAt); !t.IsZero() {
		ts = t
	}
	at.agent.Updated = ts
	if s.Model != "" {
		at.agent.Model = s.Model
	}
	content := text(s.Content)
	typ := strings.ToUpper(s.Type)
	var out []model.Event
	switch {
	case typ == "USER_INPUT" || strings.HasPrefix(strings.ToUpper(s.Source), "USER"):
		if strings.TrimSpace(content) == "" {
			return nil
		}
		if at.agent.Prompt == "" {
			at.agent.Prompt = provider.Clip(content, 4000)
		}
		if at.agent.Title == "" {
			at.agent.Title = provider.FirstLine(content, 120)
		}
		return []model.Event{{TS: ts, Kind: model.EvUser, Header: provider.FirstLine(content, 160), Body: content, Lines: provider.CountLines(content)}}
	case typ == "PLANNER_RESPONSE" || (strings.ToUpper(s.Source) == "MODEL" && len(s.ToolCalls) > 0):
		if t := strings.TrimSpace(s.Thinking); t != "" {
			out = append(out, model.Event{TS: ts, Kind: model.EvReasoning, Header: provider.FirstLine(t, 160), Body: t, Lines: provider.CountLines(t)})
		}
		if strings.TrimSpace(content) != "" {
			out = append(out, model.Event{TS: ts, Kind: model.EvText, Header: provider.FirstLine(content, 160), Body: content, Lines: provider.CountLines(content)})
		}
		for _, c := range s.ToolCalls {
			var args map[string]any
			_ = json.Unmarshal(c.Args, &args)
			body := string(c.Args)
			at.agent.ToolCount++
			out = append(out, model.Event{TS: ts, Kind: model.EvToolUse, Tool: c.Name, Header: provider.ToolHeader(c.Name, args), Body: body, Lines: provider.CountLines(body)})
		}
		return out
	case typ == "SYSTEM_MESSAGE" || typ == "CONVERSATION_HISTORY" || typ == "CHECKPOINT" || typ == "":
		return nil
	}
	// a tool step (RUN_COMMAND, VIEW_FILE, GREP_SEARCH, …): its result
	if strings.ToUpper(s.Status) == "RUNNING" && strings.TrimSpace(content) == "" {
		return nil
	}
	head := provider.FirstLine(content, 160)
	if head == "" {
		head = strings.ToLower(strings.ReplaceAll(typ, "_", " "))
	}
	return []model.Event{{TS: ts, Kind: model.EvToolResult, Tool: strings.ToLower(typ), Header: head, Body: content, Lines: provider.CountLines(content), Err: strings.Contains(strings.ToUpper(s.Status), "ERROR")}}
}

// text reads content that is a string, or a list or object holding text.
func text(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	var parts []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			parts = append(parts, x)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, k := range []string{"text", "content", "output", "message"} {
				if e, ok := x[k]; ok {
					walk(e)
				}
			}
		}
	}
	walk(v)
	return strings.Join(parts, "\n")
}

// Replay rebuilds a past subagent's stream from its transcript (and its row, for its details).
func Replay(path string) (model.Agent, []model.Event, error) {
	id := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))
	root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(path)))))
	at := &agentTail{agent: model.Agent{ID: Name + ":" + id, NativeID: id, Provider: Name, Source: path, Status: model.StatusDone, Name: "subagent"}, tail: tailer.New(path)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if db, err := open(ctx, filepath.Join(root, "conversation_summaries.db")); err == nil {
		if rs, err := queryRows(ctx, db, `WHERE conversation_id = '`+strings.ReplaceAll(id, "'", "")+`'`); err == nil && len(rs) == 1 {
			r := rs[0]
			at.agent.Title, at.agent.Parent, at.agent.Depth, at.agent.Cwd = provider.FirstLine(firstNonEmpty(r.title, r.preview), 120), r.parent, max(r.depth, 1), firstWorkspace(r.workspaces)
			at.agent.Name, at.agent.Started, at.agent.Updated = firstNonEmpty(r.agent, "subagent"), r.modified, r.modified
		}
		db.Close()
	}
	var events []model.Event
	var seq uint64
	for {
		lines, err := at.tail.Poll()
		if err != nil {
			return at.agent, events, err
		}
		if len(lines) == 0 {
			break
		}
		for _, l := range lines {
			for _, e := range at.parse(l) {
				seq++
				e.Seq, e.AgentID = seq, at.agent.ID
				events = append(events, e)
			}
		}
	}
	if len(events) == 0 {
		if _, err := os.Stat(path); err != nil {
			return at.agent, nil, fmt.Errorf("agy: no transcript for %s", id)
		}
	}
	at.agent.EventCount = len(events)
	return at.agent, events, nil
}

// ---- helpers ----

var fileURI = regexp.MustCompile(`file://[^\s",\]]+`)

func firstWorkspace(s string) string {
	if m := fileURI.FindString(s); m != "" {
		if u, err := url.Parse(m); err == nil {
			p := u.Path
			if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
				p = filepath.FromSlash(p[1:])
			}
			return strings.TrimRight(p, `/\`)
		}
	}
	return strings.TrimSpace(strings.Trim(s, `[]"`))
}

func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, " m=+"); i > 0 { // a Go time.String() with a monotonic reading
		s = s[:i]
	}
	for _, l := range []string{"2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05.999999999Z07:00", time.RFC3339Nano, "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05.999999999 -0700 MST"} {
		if t, err := time.Parse(l, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x != 0
	case float64:
		return x != 0
	case string:
		return x == "1" || strings.EqualFold(x, "true")
	case []byte:
		return string(x) == "1" || strings.EqualFold(string(x), "true")
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
