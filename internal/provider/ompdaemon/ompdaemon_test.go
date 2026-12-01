package ompdaemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/jthunderbird/hivewire/internal/model"
	"github.com/jthunderbird/hivewire/internal/provider"
)

// fixture builds a daemons tree beside an omp sessions tree, mirroring the real
// on-disk layout.
type fixture struct {
	root     string // ~/.omp/run/daemons
	sessions string // ~/.omp/agent/sessions
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	base := t.TempDir()
	f := fixture{root: filepath.Join(base, "daemons"), sessions: filepath.Join(base, "sessions")}
	for _, d := range []string{f.root, f.sessions} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// meta is the subset of a daemon's state file the tests vary.
type meta struct {
	name, id, state, owner string
	args                   []string
	application            string
	createdAt              int64
	exitCode               *int
	restarts               int
}

func (f fixture) daemon(t *testing.T, m meta) string {
	t.Helper()
	dir := filepath.Join(f.root, "ws1", "daemons", m.name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f.writeMeta(t, m)
	path := filepath.Join(dir, "output.log")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func (f fixture) writeMeta(t *testing.T, m meta) {
	t.Helper()
	if m.application == "" {
		m.application = "bash"
	}
	if m.createdAt == 0 {
		m.createdAt = time.Now().UnixMilli()
	}
	d := map[string]any{
		"name": m.name, "id": m.id, "state": m.state, "owner": m.owner,
		"createdAt": m.createdAt, "startedAt": m.createdAt, "restartCount": m.restarts,
	}
	if m.exitCode != nil {
		d["exitCode"] = *m.exitCode
		d["exitedAt"] = m.createdAt + 5000
	}
	b, err := json.Marshal(map[string]any{
		"daemon": d,
		"spec": map[string]any{
			"name": m.name, "application": m.application, "args": m.args,
			"cwd": "/work/app", "pty": true, "restart": "no",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.root, "ws1", "daemons", m.name, "meta.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	// meta.json is re-read on an mtime change, and a test can rewrite it inside
	// one filesystem timestamp tick.
	future := time.Now().Add(time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
}

// subagent writes an omp subagent transcript at the given artifacts nesting, so
// a daemon owned by it can be placed in the spawn tree.
func (f fixture) subagent(t *testing.T, sessionID string, depth int) {
	t.Helper()
	dir := filepath.Join(f.sessions, "-work-app", "2026-08-12T03-10-44-403Z_ses-parent")
	if depth > 1 {
		dir = filepath.Join(dir, "Lead")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := fmt.Sprintf(`{"type":"title","v":1,"title":""}`+"\n"+
		`{"type":"session","version":3,"id":%q,"timestamp":"2026-08-12T03:31:29.316Z","cwd":"/work/app"}`+"\n", sessionID)
	if err := os.WriteFile(filepath.Join(dir, "Scout.jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f fixture) appendOutput(t *testing.T, name string, lines ...string) {
	t.Helper()
	path := filepath.Join(f.root, "ws1", "daemons", name, "output.log")
	fh, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	for _, l := range lines {
		if _, err := fh.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
}

func poll(t *testing.T, p *Provider) []provider.Update {
	t.Helper()
	u, err := p.Poll()
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func kinds(events []model.Event) []model.EventKind {
	out := make([]model.EventKind, 0, len(events))
	for _, e := range events {
		out = append(out, e.Kind)
	}
	return out
}

func code(n int) *int { return &n }

func TestDaemonIsAdoptedFromItsStateFileAlone(t *testing.T) {
	f := newFixture(t)
	f.daemon(t, meta{name: "devserver", id: "d1", state: "running", owner: "ses-top",
		args: []string{"-c", "npm run dev"}})

	updates := poll(t, New(f.root, f.sessions, time.Now().Add(-time.Hour)))
	if len(updates) != 1 {
		t.Fatalf("updates = %+v", updates)
	}
	a := updates[0].Agent
	if a.ID != "omp-daemon:d1" || a.NativeID != "d1" {
		t.Errorf("id = %q / %q", a.ID, a.NativeID)
	}
	if a.Label() != "bash (devserver)" {
		t.Errorf("Label() = %q, want the application and the daemon's name", a.Label())
	}
	if a.Title != "npm run dev" || a.Prompt != "npm run dev" {
		t.Errorf("title/prompt = %q / %q, want the script bash was handed", a.Title, a.Prompt)
	}
	if a.Cwd != "/work/app" || a.Status != model.StatusLive {
		t.Errorf("cwd = %q status = %q", a.Cwd, a.Status)
	}
	if a.Model != "" {
		t.Errorf("Model = %q; a daemon runs no model", a.Model)
	}
	// The pane opens with the command, which no transcript line ever records.
	if got := kinds(updates[0].Events); !reflect.DeepEqual(got, []model.EventKind{model.EvToolUse}) {
		t.Fatalf("events = %v, want the synthesized launch", got)
	}
	if updates[0].Events[0].Tool != "daemon" {
		t.Errorf("tool = %q", updates[0].Events[0].Tool)
	}
}

func TestNonBashDaemonKeepsItsWholeCommandLine(t *testing.T) {
	f := newFixture(t)
	f.daemon(t, meta{name: "probe", id: "d1", state: "running", owner: "ses-top",
		application: "omp", args: []string{"--no-session"}})

	a := poll(t, New(f.root, f.sessions, time.Now().Add(-time.Hour)))[0].Agent
	if a.Title != "omp --no-session" {
		t.Fatalf("title = %q, want the application and its arguments", a.Title)
	}
}

func TestOutputIsStreamedAsItIsAppended(t *testing.T) {
	f := newFixture(t)
	f.daemon(t, meta{name: "devserver", id: "d1", state: "running", owner: "ses-top",
		args: []string{"-c", "npm run dev"}})
	p := New(f.root, f.sessions, time.Now().Add(-time.Hour))
	poll(t, p)

	f.appendOutput(t, "devserver", "ready on :3000")
	updates := poll(t, p)
	if len(updates) != 1 {
		t.Fatalf("updates = %+v", updates)
	}
	if got := kinds(updates[0].Events); !reflect.DeepEqual(got, []model.EventKind{model.EvToolResult}) {
		t.Fatalf("events = %v", got)
	}
	if body := updates[0].Events[0].Body; body != "ready on :3000" {
		t.Fatalf("body = %q", body)
	}
	if again := poll(t, p); len(again) != 0 {
		t.Fatalf("nothing changed, so nothing should be reported: %+v", again)
	}
}

func TestStateFileDecidesHowADaemonEnded(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state string
		code  *int
		want  model.Status
	}{
		{"clean exit", "exited", code(0), model.StatusDone},
		{"non-zero exit", "exited", code(1), model.StatusError},
		// 128+n is "killed by signal n" — how a daemon that was asked to stop
		// ends, which is a normal ending rather than a failure.
		{"killed by a signal", "exited", code(143), model.StatusDone},
		{"failed to start", "failed", nil, model.StatusError},
		{"stopped on request", "stopped", nil, model.StatusDone},
		{"still starting", "starting", nil, model.StatusLive},
		{"waiting to be ready", "ready", nil, model.StatusLive},
		{"restarting", "restarting", nil, model.StatusLive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			m := meta{name: "d", id: "d1", state: "running", owner: "ses-top", args: []string{"-c", "run"}}
			f.daemon(t, m)
			p := New(f.root, f.sessions, time.Now().Add(-time.Hour))
			poll(t, p)

			m.state, m.exitCode = tc.state, tc.code
			f.writeMeta(t, m)
			updates := poll(t, p)
			if len(updates) != 1 {
				t.Fatalf("the state change should be reported: %+v", updates)
			}
			if got := updates[0].Agent.Status; got != tc.want {
				t.Fatalf("status = %q, want %q", got, tc.want)
			}
			if tc.want == model.StatusLive {
				// Nothing settled, so nothing is worth saying out loud either.
				if evs := updates[0].Events; len(evs) != 0 {
					t.Fatalf("events = %v, want none for a state that is still live", kinds(evs))
				}
				return
			}
			if got := kinds(updates[0].Events); !reflect.DeepEqual(got, []model.EventKind{model.EvStatus}) {
				t.Fatalf("events = %v, want the status change", got)
			}
			// omp records an exit time alongside an exit code; without one
			// there is nothing to measure against.
			if tc.code != nil && updates[0].Agent.DurationMS <= 0 {
				t.Errorf("DurationMS = %d", updates[0].Agent.DurationMS)
			}
		})
	}
}

func TestSilentDaemonStaysLive(t *testing.T) {
	f := newFixture(t)
	f.daemon(t, meta{name: "devserver", id: "d1", state: "running", owner: "ses-top",
		args: []string{"-c", "npm run dev"}})
	p := New(f.root, f.sessions, time.Now().Add(-time.Hour))
	poll(t, p)

	// A dev server or a watcher can sit quiet for hours. Unlike a transcript,
	// the state file answers the question directly, so silence proves nothing
	// and there is no idle fallback to trip over it.
	for i := 0; i < 5; i++ {
		if updates := poll(t, p); len(updates) != 0 {
			t.Fatalf("silence settled the daemon: %+v", updates)
		}
	}
}

func TestDaemonOwnedBySubagentSitsBelowItInTheSpawnTree(t *testing.T) {
	f := newFixture(t)
	f.subagent(t, "ses-child", 1)
	f.daemon(t, meta{name: "d", id: "d1", state: "running", owner: "ses-child", args: []string{"-c", "run"}})

	a := poll(t, New(f.root, f.sessions, time.Now().Add(-time.Hour)))[0].Agent
	if a.Depth != 2 {
		t.Errorf("Depth = %d, want one below the depth-1 subagent that started it", a.Depth)
	}
	if a.Parent != "ses-child" {
		t.Errorf("Parent = %q", a.Parent)
	}
	// Resolving in the daemon's own namespace would find nothing: the owner is
	// an omp agent, never another daemon.
	if got, want := a.ParentKey(), "omp:ses-child"; got != want {
		t.Errorf("ParentKey() = %q, want %q", got, want)
	}
}

func TestDaemonOwnedByATopLevelSessionIsOneLevelDeep(t *testing.T) {
	f := newFixture(t)
	f.daemon(t, meta{name: "d", id: "d1", state: "running", owner: "ses-nobody-tracks",
		args: []string{"-c", "run"}})

	a := poll(t, New(f.root, f.sessions, time.Now().Add(-time.Hour)))[0].Agent
	if a.Depth != 1 {
		t.Fatalf("Depth = %d, want 1 when no tracked agent sits above it", a.Depth)
	}
}

func TestPreexistingDaemonsAreBacklogNotLive(t *testing.T) {
	f := newFixture(t)
	old := time.Now().Add(-time.Hour).UnixMilli()
	f.daemon(t, meta{name: "d", id: "d1", state: "running", owner: "ses-top",
		args: []string{"-c", "run"}, createdAt: old})
	f.appendOutput(t, "d", "output from before hivewire started")

	updates := poll(t, New(f.root, f.sessions, time.Now()))
	if len(updates) != 1 {
		t.Fatalf("updates = %+v", updates)
	}
	a := updates[0].Agent
	if !a.Backlog || a.Status != model.StatusDone {
		t.Fatalf("pre-existing daemon = %+v", a)
	}
	if len(updates[0].Events) != 0 {
		t.Fatalf("backlog daemons must not be replayed, got %d events", len(updates[0].Events))
	}
	// …but its command is still indexed, so history search can match it.
	if a.Prompt != "run" {
		t.Errorf("Prompt = %q", a.Prompt)
	}
}

func TestBacklogDaemonThatKeepsWritingTakesALivePane(t *testing.T) {
	f := newFixture(t)
	old := time.Now().Add(-time.Hour).UnixMilli()
	f.daemon(t, meta{name: "d", id: "d1", state: "running", owner: "ses-top",
		args: []string{"-c", "run"}, createdAt: old})

	p := New(f.root, f.sessions, time.Now())
	if u := poll(t, p); len(u) != 1 || !u[0].Agent.Backlog {
		t.Fatalf("pre-existing daemon = %+v", u)
	}

	f.appendOutput(t, "d", "still going")
	updates := poll(t, p)
	if len(updates) != 1 {
		t.Fatalf("updates = %+v", updates)
	}
	a := updates[0].Agent
	if a.Backlog || a.Status != model.StatusLive {
		t.Fatalf("a daemon that is still writing stayed backlog: %+v", a)
	}
}

func TestRestartIsReportedAndReopensTheDaemon(t *testing.T) {
	f := newFixture(t)
	m := meta{name: "d", id: "d1", state: "running", owner: "ses-top", args: []string{"-c", "run"}}
	f.daemon(t, m)
	p := New(f.root, f.sessions, time.Now().Add(-time.Hour))
	poll(t, p)

	m.state, m.exitCode = "exited", code(1)
	f.writeMeta(t, m)
	if u := poll(t, p); len(u) != 1 || u[0].Agent.Status != model.StatusError {
		t.Fatalf("exit did not settle the daemon: %+v", u)
	}

	m.state, m.exitCode, m.restarts = "running", nil, 1
	f.writeMeta(t, m)
	updates := poll(t, p)
	if len(updates) != 1 {
		t.Fatalf("updates = %+v", updates)
	}
	if updates[0].Agent.Status != model.StatusLive {
		t.Fatalf("status = %q, want live after omp restarted it", updates[0].Agent.Status)
	}
	// The restart is worth saying out loud — output.log is rewritten from the
	// top, so the pane is about to repeat itself — and the pane has to go green
	// again behind it.
	if got := kinds(updates[0].Events); !reflect.DeepEqual(got, []model.EventKind{model.EvNotice, model.EvStatus}) {
		t.Fatalf("events = %v, want the restart notice then the status change", got)
	}
}

func TestReapedDaemonIsFinished(t *testing.T) {
	f := newFixture(t)
	f.daemon(t, meta{name: "d", id: "d1", state: "running", owner: "ses-top", args: []string{"-c", "run"}})
	p := New(f.root, f.sessions, time.Now().Add(-time.Hour))
	poll(t, p)

	// omp removes the directory once it is done with a daemon; nothing more
	// will ever be learned about it.
	if err := os.Remove(filepath.Join(f.root, "ws1", "daemons", "d", "meta.json")); err != nil {
		t.Fatal(err)
	}
	updates := poll(t, p)
	if len(updates) != 1 || updates[0].Agent.Status != model.StatusDone {
		t.Fatalf("reaped daemon = %+v", updates)
	}
}

func TestReplayRebuildsTheStreamFromDisk(t *testing.T) {
	f := newFixture(t)
	output := f.daemon(t, meta{name: "d", id: "d1", state: "exited", owner: "ses-top",
		args: []string{"-c", "run the thing"}, exitCode: code(0)})
	f.appendOutput(t, "d", "line one", "line two")

	a, events, err := Replay(output)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != "omp-daemon:d1" || a.Status != model.StatusDone {
		t.Fatalf("agent = %+v", a)
	}
	if a.Prompt != "run the thing" || a.ParentKey() != "omp:ses-top" {
		t.Fatalf("metadata = %q / %q", a.Prompt, a.ParentKey())
	}
	if got := kinds(events); !reflect.DeepEqual(got, []model.EventKind{model.EvToolUse, model.EvToolResult}) {
		t.Fatalf("events = %v", got)
	}
	if body := events[1].Body; body != "line one\nline two" {
		t.Fatalf("body = %q", body)
	}
}

func TestReplayWithoutAStateFileFails(t *testing.T) {
	if _, _, err := Replay(filepath.Join(t.TempDir(), "output.log")); err == nil {
		t.Fatal("expected an error when the daemon's state file is gone")
	}
}
