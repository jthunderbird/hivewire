// Package ompdaemon adapts omp daemons — long-running named processes an omp
// agent starts with the hub tool's "start" operation, the closest thing omp has
// to Claude Code's background Bash tasks.
//
// Unlike every other source hivewire reads, a daemon is fully self-describing
// on disk and needs no transcript archaeology at all:
//
//	~/.omp/run/daemons/<workspace>/daemons/<name>/meta.json   ← spec + lifecycle
//	~/.omp/run/daemons/<workspace>/daemons/<name>/output.log  ← raw stdout/stderr
//
// meta.json carries the command that was launched, its working directory, its
// state, its exit code and its restart count, and omp rewrites it as the daemon
// moves through them. output.log is appended live and tails like any other
// transcript — usually through a PTY, so it carries ANSI colour.
//
// meta.json also names an owner: the omp session id of the agent that started
// the daemon. That is exactly the native id internal/provider/omp registers its
// agents under, so a daemon points at the agent that launched it for free.
//
// omp's other background mechanism — a bash tool call with "async": true,
// which becomes a numbered bg_N job — is deliberately not handled here. Its
// output never reaches disk incrementally; it arrives whole, at completion, in
// the parent's hub tool result. There is nothing to stream.
package ompdaemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jthunderbird/hivewire/internal/model"
	"github.com/jthunderbird/hivewire/internal/provider"
	"github.com/jthunderbird/hivewire/internal/provider/omp"
	"github.com/jthunderbird/hivewire/internal/tailer"
)

// Name is the provider identifier used in agent IDs and the UI.
const Name = "omp-daemon"

// Provider discovers omp daemons and tails their output.
type Provider struct {
	root    string    // ~/.omp/run/daemons
	ompRoot string    // ~/.omp/agent/sessions, read only to place an owner in the spawn tree
	since   time.Time // daemons created before this are history, not live

	daemons map[string]*daemonTail // meta.json path -> daemon

	// owners memoizes how deep each omp session sits in the spawn tree. A miss
	// is cached as zero, so a daemon started by a top-level session does not
	// rescan the sessions tree on every poll.
	owners map[string]int
}

// New returns a provider over the given daemons directory. ompRoot is the omp
// sessions directory, read only to work out how deep a daemon's owner sits.
// Daemons created before since are indexed as backlog rather than streamed.
func New(root, ompRoot string, since time.Time) *Provider {
	return &Provider{
		root:    root,
		ompRoot: ompRoot,
		since:   since,
		daemons: map[string]*daemonTail{},
		owners:  map[string]int{},
	}
}

func (p *Provider) Name() string { return Name }

// metaFile is the on-disk record omp keeps for one daemon.
type metaFile struct {
	Daemon struct {
		Name         string `json:"name"`
		ID           string `json:"id"`
		State        string `json:"state"`
		PID          int    `json:"pid"`
		CreatedAt    int64  `json:"createdAt"`
		StartedAt    int64  `json:"startedAt"`
		ReadyAt      int64  `json:"readyAt"`
		ExitedAt     int64  `json:"exitedAt"`
		ExitCode     *int   `json:"exitCode"`
		RestartCount int    `json:"restartCount"`
		OutputBytes  int64  `json:"outputBytes"`
		Owner        string `json:"owner"`
	} `json:"daemon"`
	Spec struct {
		Application string   `json:"application"`
		Args        []string `json:"args"`
		Cwd         string   `json:"cwd"`
		PTY         bool     `json:"pty"`
		Restart     string   `json:"restart"`
	} `json:"spec"`
}

type daemonTail struct {
	agent    model.Agent
	tail     *tailer.Tailer
	metaPath string
	metaMod  time.Time
	restarts int
	state    string
	exit     *int          // nil until the daemon has exited
	gone     bool          // meta.json removed: omp has reaped the daemon
	init     []model.Event // the synthesized launch event, emitted once
	finished bool
	dirty    bool
}

// Poll adopts newly created daemons and drains everything appended since the
// last call.
func (p *Provider) Poll() ([]provider.Update, error) {
	p.discover()

	var updates []provider.Update
	for _, dt := range p.daemons {
		var events []model.Event
		if len(dt.init) > 0 {
			events = append(events, dt.init...)
			dt.init = nil
			dt.dirty = true
		}

		meta, changed := p.refresh(dt)
		if changed {
			events = append(events, dt.applyMeta(meta)...)
			dt.dirty = true
		}
		// A state file that says the daemon is running again outranks whatever
		// hivewire concluded earlier: omp restarted it, or it never really
		// stopped. A backlog daemon is left alone — a state file left behind by
		// a previous omp run says "running" forever, and only real output
		// proves otherwise.
		if !dt.agent.Backlog && !dt.gone && statusFor(dt.state, dt.exit) == model.StatusLive {
			// The state file is the evidence here rather than any output, so the
			// batch handed to Wake says so directly.
			running := []model.Event{{Kind: model.EvToolResult}}
			if ev := provider.Wake(&dt.agent, &dt.finished, dt.agent.Status, running); ev != nil {
				events = append(events, *ev)
				dt.dirty = true
			}
		}

		lines, err := dt.tail.Poll()
		if err != nil {
			continue
		}
		if len(lines) > 0 {
			body := joinLines(lines)
			output := model.Event{
				Kind:   model.EvToolResult,
				Header: provider.FirstLine(body, 160),
				Body:   body,
				Lines:  provider.CountLines(body),
			}
			// A daemon writing to its log is running again, whatever its last
			// recorded state said — a restart rewrites the file from the top.
			if ev := provider.Wake(&dt.agent, &dt.finished, dt.agent.Status, []model.Event{output}); ev != nil {
				events = append(events, *ev)
				dt.dirty = true
			}
			events = append(events, output)
			dt.agent.Updated = time.Now()
			dt.dirty = true
		}

		if st, settled := dt.settle(); settled {
			events = append(events, model.Event{
				Kind:   model.EvStatus,
				Header: "agent " + string(st),
				Err:    st == model.StatusError,
			})
			dt.dirty = true
		}

		if !dt.dirty {
			continue
		}
		dt.dirty = false
		dt.agent.EventCount += len(events)
		id := dt.agent.ID
		for i := range events {
			events[i].AgentID = id
			if events[i].TS.IsZero() {
				events[i].TS = time.Now()
			}
		}
		updates = append(updates, provider.Update{Agent: dt.agent, Events: events})
	}
	return updates, nil
}

// discover adopts daemons that appeared since the last tick.
func (p *Provider) discover() {
	matches, err := filepath.Glob(filepath.Join(p.root, "*", "daemons", "*", "meta.json"))
	if err != nil {
		return
	}
	for _, metaPath := range matches {
		if _, ok := p.daemons[metaPath]; ok {
			continue
		}
		meta, mod, ok := readMeta(metaPath)
		if !ok || meta.Daemon.ID == "" {
			continue // half-written; retry next tick
		}

		output := filepath.Join(filepath.Dir(metaPath), "output.log")
		created := msTime(meta.Daemon.CreatedAt)
		if created.IsZero() {
			created = mod
		}

		dt := &daemonTail{
			agent: model.Agent{
				ID:       Name + ":" + meta.Daemon.ID,
				NativeID: meta.Daemon.ID,
				Provider: Name,
				// A daemon runs no model at all, like a background Bash task.
				Name:     firstNonEmpty(meta.Spec.Application, "daemon"),
				Nickname: meta.Daemon.Name,
				Title:    provider.FirstLine(command(meta), 120),
				Prompt:   command(meta),
				Cwd:      meta.Spec.Cwd,
				Parent:   meta.Daemon.Owner,
				// The owner is an omp session or subagent, never another
				// daemon, so its name is looked up in that namespace.
				ParentProvider: omp.Name,
				Depth:          p.ownerDepth(meta.Daemon.Owner) + 1,
				Source:         output,
				Started:        created,
				Updated:        created,
				Status:         model.StatusLive,
			},
			tail:     tailer.New(output),
			metaPath: metaPath,
			metaMod:  mod,
			restarts: meta.Daemon.RestartCount,
			dirty:    true,
		}
		dt.applyMeta(meta)

		if created.Before(p.since) {
			// Index it for history, but do not replay it into a live pane.
			dt.agent.Backlog = true
			dt.agent.Status = model.StatusDone
			dt.finished = true
			dt.tail.SeekEnd()
		} else {
			dt.init = []model.Event{launchEvent(meta, created)}
		}
		p.daemons[metaPath] = dt
	}
}

// refresh re-reads meta.json when omp has rewritten it, which is how a state
// change reaches hivewire.
func (p *Provider) refresh(dt *daemonTail) (metaFile, bool) {
	fi, err := os.Stat(dt.metaPath)
	if err != nil {
		// omp reaps the directory once it is done with a daemon. Nothing more
		// will ever be learned about it, so it is finished by definition —
		// settle turns that into the status change.
		if os.IsNotExist(err) {
			dt.gone = true
		}
		return metaFile{}, false
	}
	if !fi.ModTime().After(dt.metaMod) {
		return metaFile{}, false
	}
	meta, mod, ok := readMeta(dt.metaPath)
	if !ok {
		return metaFile{}, false
	}
	dt.metaMod = mod
	return meta, true
}

// applyMeta folds a freshly read meta.json into the agent, returning any events
// the change itself is worth reporting.
func (dt *daemonTail) applyMeta(meta metaFile) []model.Event {
	if meta.Daemon.ID == "" {
		return nil
	}
	var events []model.Event

	if meta.Daemon.RestartCount > dt.restarts {
		// A restarted daemon rewrites output.log from the top; the tailer
		// notices the file shrink and re-reads it, so say why the output is
		// about to repeat itself. Clearing Backlog here is what lets the wake
		// in Poll take it: a restart is proof the daemon is not history.
		events = append(events, model.Event{
			Kind:   model.EvNotice,
			Header: fmt.Sprintf("daemon restarted (%d)", meta.Daemon.RestartCount),
		})
		dt.restarts = meta.Daemon.RestartCount
		dt.agent.Backlog = false
	}

	dt.state, dt.exit = meta.Daemon.State, meta.Daemon.ExitCode
	dt.agent.Cwd = meta.Spec.Cwd
	if t := msTime(meta.Daemon.ExitedAt); !t.IsZero() {
		dt.agent.Updated = t
	} else if t := msTime(meta.Daemon.StartedAt); t.After(dt.agent.Updated) {
		dt.agent.Updated = t
	}
	return events
}

// settle maps the daemon's recorded state onto a status.
//
// There is no idle fallback here, unlike every other provider. Silence from a
// daemon means nothing — a dev server or a watcher can sit quiet for hours and
// still be perfectly alive — and unlike a transcript, the state file answers
// the question directly, so guessing from it would only ever be wrong.
func (dt *daemonTail) settle() (model.Status, bool) {
	if dt.finished {
		return dt.agent.Status, false
	}
	want := statusFor(dt.state, dt.exit)
	if dt.gone {
		want = model.StatusDone
	}
	if want == model.StatusLive {
		return dt.agent.Status, false
	}
	dt.finished = true
	dt.agent.Status = want
	dt.agent.DurationMS = duration(dt.agent)
	return want, true
}

// statusFor maps one of omp's daemon states onto hivewire's three.
func statusFor(state string, code *int) model.Status {
	switch state {
	case "starting", "running", "ready", "restarting", "stopping", "":
		return model.StatusLive
	case "failed":
		return model.StatusError
	case "exited":
		// A daemon that was asked to stop exits non-zero on the signal that
		// stopped it, which is a normal ending rather than a failure.
		if code != nil && *code != 0 && *code < 128 {
			return model.StatusError
		}
		return model.StatusDone
	}
	return model.StatusDone
}

// launchEvent synthesizes the tool call a daemon never gets a transcript line
// for, so a pane opens with the command that started it.
func launchEvent(meta metaFile, ts time.Time) model.Event {
	cmd := command(meta)
	head := "daemon  " + meta.Daemon.Name
	if cmd != "" {
		head += " · " + provider.FirstLine(cmd, 140)
	}
	return model.Event{
		TS:     ts,
		Kind:   model.EvToolUse,
		Tool:   "daemon",
		Header: head,
		Body:   cmd,
		Lines:  provider.CountLines(cmd),
	}
}

// command renders the daemon's command line the way a person would have typed
// it. "bash -c <script>" is the common shape and reads better as just the
// script, which is also what omp shows as the job's label.
func command(meta metaFile) string {
	sp := meta.Spec
	if len(sp.Args) == 2 && sp.Args[0] == "-c" {
		return sp.Args[1]
	}
	return strings.TrimSpace(sp.Application + " " + strings.Join(sp.Args, " "))
}

// ownerDepth reports how deep the omp agent that started this daemon sits in
// the spawn tree, so the daemon can sit one level below it. Zero means the
// owner is a top-level session rather than an agent hivewire tracks, which
// leaves the daemon at depth one — the same place a subagent of that session
// would sit.
func (p *Provider) ownerDepth(owner string) int {
	if owner == "" {
		return 0
	}
	if d, ok := p.owners[owner]; ok {
		return d
	}
	p.scanOwners()
	if _, ok := p.owners[owner]; !ok {
		p.owners[owner] = 0 // a top-level session; do not rescan for it again
	}
	return p.owners[owner]
}

// scanOwners maps every omp subagent transcript's session id to its depth,
// which omp encodes as artifacts-directory nesting.
func (p *Provider) scanOwners() {
	if p.ompRoot == "" {
		return
	}
	for depth, pattern := range map[int]string{
		1: filepath.Join(p.ompRoot, "*", "*", "*.jsonl"),
		2: filepath.Join(p.ompRoot, "*", "*", "*", "*.jsonl"),
	} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			continue
		}
		for _, path := range matches {
			if id := sessionID(path); id != "" {
				p.owners[id] = depth
			}
		}
	}
}

// sessionIDLines bounds how far into a transcript the session line is looked
// for; omp writes it second, after the title.
const sessionIDLines = 40

// sessionID reads the session id an omp transcript opens with.
func sessionID(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 0; n < sessionIDLines && sc.Scan(); n++ {
		var l struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		if l.Type == "session" {
			return l.ID
		}
	}
	return ""
}

// Replay rebuilds a finished daemon's stream from its output file and the
// meta.json beside it. path is the record's Source field.
func Replay(path string) (model.Agent, []model.Event, error) {
	metaPath := filepath.Join(filepath.Dir(path), "meta.json")
	meta, mod, ok := readMeta(metaPath)
	if !ok {
		return model.Agent{}, nil, fmt.Errorf("omp-daemon: cannot read %s", metaPath)
	}

	created := msTime(meta.Daemon.CreatedAt)
	if created.IsZero() {
		created = mod
	}
	agent := model.Agent{
		ID:             Name + ":" + meta.Daemon.ID,
		NativeID:       meta.Daemon.ID,
		Provider:       Name,
		Name:           firstNonEmpty(meta.Spec.Application, "daemon"),
		Nickname:       meta.Daemon.Name,
		Title:          provider.FirstLine(command(meta), 120),
		Prompt:         command(meta),
		Cwd:            meta.Spec.Cwd,
		Parent:         meta.Daemon.Owner,
		ParentProvider: omp.Name,
		Source:         path,
		Started:        created,
		Updated:        created,
		Status:         model.StatusDone,
	}

	var events []model.Event
	var seq uint64
	add := func(e model.Event) {
		seq++
		e.Seq = seq
		e.AgentID = agent.ID
		if e.TS.IsZero() {
			e.TS = time.Now()
		}
		events = append(events, e)
	}
	add(launchEvent(meta, created))

	t := tailer.New(path)
	for {
		lines, err := t.Poll()
		if err != nil {
			return agent, events, err
		}
		if len(lines) == 0 {
			break
		}
		body := joinLines(lines)
		add(model.Event{
			Kind:   model.EvToolResult,
			Header: provider.FirstLine(body, 160),
			Body:   body,
			Lines:  provider.CountLines(body),
		})
	}

	if t := msTime(meta.Daemon.ExitedAt); !t.IsZero() {
		agent.Updated = t
	}
	agent.Status = statusFor(meta.Daemon.State, meta.Daemon.ExitCode)
	agent.DurationMS = duration(agent)
	agent.EventCount = len(events)
	return agent, events, nil
}

// readMeta decodes one daemon's meta.json along with its modification time.
func readMeta(path string) (metaFile, time.Time, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return metaFile{}, time.Time{}, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return metaFile{}, time.Time{}, false
	}
	var meta metaFile
	if json.Unmarshal(b, &meta) != nil {
		return metaFile{}, time.Time{}, false
	}
	return meta, fi.ModTime(), true
}

// joinLines rebuilds a chunk of raw output from the lines the tailer split.
func joinLines(lines [][]byte) string {
	return string(bytes.Join(lines, []byte("\n")))
}

// msTime converts one of omp's millisecond epochs, treating zero as unset.
func msTime(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// duration reports the daemon's wall time, never negative.
func duration(a model.Agent) int64 {
	if a.Started.IsZero() || a.Updated.Before(a.Started) {
		return 0
	}
	return a.Updated.Sub(a.Started).Milliseconds()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
