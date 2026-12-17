package agy

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jthunderbird/hivewire/internal/model"
)

// Schema is agy 1.6.0's.
const Schema = "CREATE TABLE `conversation_summaries` (`conversation_id` text,`title` text NOT NULL DEFAULT \"\",`preview` text NOT NULL DEFAULT \"\",`step_count` integer NOT NULL DEFAULT 0,`last_modified_time` datetime NOT NULL,`workspace_uris` text NOT NULL,`status` text NOT NULL DEFAULT \"\",`source` text NOT NULL DEFAULT \"\",`project_id` text NOT NULL DEFAULT \"\",`agent_name` text NOT NULL DEFAULT \"\",`parent_conversation_id` text NOT NULL DEFAULT \"\",`nesting_depth` integer NOT NULL DEFAULT 0,`battle_id` text NOT NULL DEFAULT \"\",`winning_conversation_id` text NOT NULL DEFAULT \"\",`not_fully_idle` numeric NOT NULL DEFAULT false,`killed` numeric NOT NULL DEFAULT false,`last_user_input_time` datetime NOT NULL,`last_user_input_step_index` integer NOT NULL DEFAULT -1,`app_data_dir` text NOT NULL DEFAULT \"\",`raw_summary` blob,`group_id` text NOT NULL DEFAULT \"\",PRIMARY KEY (`conversation_id`));"

func fixture(t *testing.T) (string, *sql.DB) {
	t.Helper()
	root := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(Schema); err != nil {
		t.Fatal(err)
	}
	return root, db
}

func put(t *testing.T, db *sql.DB, id, parent string, depth int, status string, notIdle, killed bool, at time.Time) {
	t.Helper()
	_, err := db.Exec(`INSERT OR REPLACE INTO conversation_summaries (conversation_id, title, preview, agent_name, last_modified_time, workspace_uris,
		status, not_fully_idle, killed, parent_conversation_id, nesting_depth, last_user_input_time) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, "", "count the markdown files", "explorer", at, "file:///w/p", status, notIdle, killed, parent, depth, at)
	if err != nil {
		t.Fatal(err)
	}
}

func TestSubagentLifecycle(t *testing.T) {
	root, db := fixture(t)
	start := time.Now().Add(-time.Minute)
	put(t, db, "top", "", 0, "CASCADE_RUN_STATUS_RUNNING", false, false, time.Now())
	put(t, db, "old", "top", 1, "CASCADE_RUN_STATUS_IDLE", false, false, start.Add(-time.Hour))
	put(t, db, "sub", "top", 1, "CASCADE_RUN_STATUS_RUNNING", false, false, time.Now())
	tr := Transcript(root, "sub")
	os.MkdirAll(filepath.Dir(tr), 0o755)
	os.WriteFile(tr, []byte(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-17T10:00:00Z","content":"count the markdown files"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","thinking":"find them","content":"Looking.","tool_calls":[{"name":"run_command","args":{"command":"ls *.md"}}]}
{"step_index":2,"source":"SYSTEM","type":"RUN_COMMAND","status":"DONE","content":"a.md\nb.md"}
not json
`), 0o644)

	p := New(root, start)
	p.every = 0
	ups, _ := p.Poll()
	got := map[string]model.Agent{}
	evs := map[string][]model.Event{}
	for _, u := range ups {
		got[u.Agent.ID] = u.Agent
		evs[u.Agent.ID] = append(evs[u.Agent.ID], u.Events...)
	}
	if _, ok := got["agy:top"]; ok {
		t.Fatal("a conversation a person started is not a subagent")
	}
	if a := got["agy:old"]; !a.Backlog || a.Status != model.StatusDone {
		t.Fatalf("old: %+v", a)
	}
	a := got["agy:sub"]
	if a.Status != model.StatusLive || a.Parent != "top" || a.Depth != 1 || a.Cwd != "/w/p" || a.Name != "explorer" || a.Title != "count the markdown files" || a.ToolCount != 1 {
		t.Fatalf("sub: %+v", a)
	}
	var kinds []model.EventKind
	for _, e := range evs["agy:sub"] {
		kinds = append(kinds, e.Kind)
	}
	want := []model.EventKind{model.EvUser, model.EvReasoning, model.EvText, model.EvToolUse, model.EvToolResult}
	if len(kinds) != len(want) {
		t.Fatalf("events %v want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("events %v want %v", kinds, want)
		}
	}
	// the row says it finished
	put(t, db, "sub", "top", 1, "CASCADE_RUN_STATUS_IDLE", false, false, time.Now())
	ups, _ = p.Poll()
	if len(ups) != 1 || ups[0].Agent.Status != model.StatusDone {
		t.Fatalf("after idle: %+v", ups)
	}
	// background work going counts as running again; killed is an error
	put(t, db, "sub", "top", 1, "CASCADE_RUN_STATUS_IDLE", true, false, time.Now())
	if ups, _ = p.Poll(); len(ups) != 1 || ups[0].Agent.Status != model.StatusLive {
		t.Fatalf("not fully idle: %+v", ups)
	}
	put(t, db, "sub", "top", 1, "CASCADE_RUN_STATUS_IDLE", false, true, time.Now())
	if ups, _ = p.Poll(); len(ups) != 1 || ups[0].Agent.Status != model.StatusError {
		t.Fatalf("killed: %+v", ups)
	}

	ra, revs, err := Replay(tr)
	if err != nil || ra.Parent != "top" || ra.Name != "explorer" || len(revs) != 5 {
		t.Fatalf("replay: %+v %d %v", ra, len(revs), err)
	}
}

func TestNoDatabase(t *testing.T) {
	p := New(t.TempDir(), time.Now())
	if ups, err := p.Poll(); err != nil || len(ups) != 0 {
		t.Fatalf("%v %v", ups, err)
	}
}
