// Package model defines the provider-neutral types that flow through hivewire:
// an Agent (one subagent run) and the Events it emits.
package model

import "time"

// Status is the lifecycle state of an agent, and drives title-bar color.
type Status string

const (
	StatusLive  Status = "live"  // green
	StatusDone  Status = "done"  // gray
	StatusError Status = "error" // red
)

// Tokens is the running token accounting for an agent.
type Tokens struct {
	In            int `json:"in"`
	Out           int `json:"out"`
	CacheRead     int `json:"cache_read"`
	CacheWrite    int `json:"cache_write"`
	Reasoning     int `json:"reasoning"`
	Total         int `json:"total"`
	ContextWindow int `json:"context_window"`
}

// Agent is one subagent run, normalized across providers.
type Agent struct {
	ID       string `json:"id"`       // globally unique: "<provider>:<native id>"
	NativeID string `json:"nativeId"` // provider-local id
	Provider string `json:"provider"` // "claude" | "codex" | "opencode" | "omp" | "agy" | "claude-background"
	Model    string `json:"model"`    // empty for claude-background: it runs no model at all

	Name     string `json:"name"`     // claude: agentType; codex: basename(agent_path); opencode: agent
	Nickname string `json:"nickname"` // codex only
	Title    string `json:"title"`    // claude: Task description; codex: derived; opencode: session title
	Prompt   string `json:"prompt"`   // the task the agent was given, for search
	Depth    int    `json:"depth"`
	Parent   string `json:"parent"` // native id of the session or agent that spawned this one

	// ParentProvider names the provider that owns Parent, for the cases where it
	// is not this agent's own. A Claude Code background Bash task is launched by
	// a "claude" session or subagent, never by another "claude-background" task,
	// so resolving its parent in its own namespace finds nothing. Empty means
	// Provider, which is true of every agent that spawns its own kind.
	ParentProvider string `json:"parentProvider,omitempty"`

	// ParentLabel names the spawning agent when it is itself one hivewire
	// tracks, which is what makes a nested subagent legible: without it, depth
	// alone says an agent was nested but not by whom. Empty means the parent is
	// an ordinary top-level session.
	ParentLabel string `json:"parentLabel,omitempty"`

	Cwd         string `json:"cwd"`
	GitBranch   string `json:"gitBranch"`
	Sandbox     string `json:"sandbox"`
	Approval    string `json:"approval"`
	Effort      string `json:"effort"`
	SessionKind string `json:"sessionKind"`
	CLIVersion  string `json:"cliVersion"`

	Source string `json:"source"` // transcript path on disk, or database path for opencode

	Started time.Time `json:"started"`
	Updated time.Time `json:"updated"`
	Status  Status    `json:"status"`

	// Backlog marks a transcript that already existed when hivewire started.
	// It is indexed for the history browser but never occupies a live slot and
	// its contents are not streamed, so launching hivewire does not replay
	// every subagent ever run.
	Backlog bool `json:"backlog,omitempty"`

	Tokens     Tokens `json:"tokens"`
	ToolCount  int    `json:"toolCount"`
	EventCount int    `json:"eventCount"`
	Bytes      int64  `json:"bytes"`   // bytes currently held in the ring buffer
	Dropped    int    `json:"dropped"` // events evicted by the ring buffer
	DurationMS int64  `json:"durationMs"`
}

// Key is this agent's identity in the "<provider>:<native id>" namespace that
// parent lookups are resolved against.
func (a Agent) Key() string { return a.Provider + ":" + a.NativeID }

// ParentKey is the same identity for whatever spawned this agent, honouring
// ParentProvider so a cross-provider parent resolves in its own namespace.
// It is empty when the agent records no parent.
func (a Agent) ParentKey() string {
	if a.Parent == "" {
		return ""
	}
	if a.ParentProvider != "" {
		return a.ParentProvider + ":" + a.Parent
	}
	return a.Provider + ":" + a.Parent
}

// Label is the short human name for a pane title bar.
func (a Agent) Label() string {
	if a.Nickname != "" && a.Name != "" {
		return a.Name + " (" + a.Nickname + ")"
	}
	if a.Name != "" {
		return a.Name
	}
	return a.NativeID
}

// EventKind classifies a stream entry.
type EventKind string

const (
	EvText       EventKind = "text"        // assistant prose
	EvReasoning  EventKind = "reasoning"   // thinking / reasoning summary
	EvToolUse    EventKind = "tool_use"    // tool invocation
	EvToolResult EventKind = "tool_result" // tool output
	EvUser       EventKind = "user"        // prompt / injected message
	EvStatus     EventKind = "status"      // lifecycle transition
	EvNotice     EventKind = "notice"      // out-of-band message: hivewire's own warnings (buffer wrap, parse error) or one the harness injected. Err decides whether it reads as a failure
)

// Overflow points at output the *agent harness itself* truncated before it ever
// reached the transcript. The full bytes are still on disk at Path, so the
// viewer can fetch them on demand.
type Overflow struct {
	Path string `json:"path"`
	Note string `json:"note"`
}

// Event is one entry in an agent's stream.
type Event struct {
	Seq      uint64    `json:"seq"`
	AgentID  string    `json:"agentId"`
	TS       time.Time `json:"ts"`
	Kind     EventKind `json:"kind"`
	Tool     string    `json:"tool,omitempty"`
	Header   string    `json:"header"`         // always-visible one-liner
	Body     string    `json:"body,omitempty"` // full text, never truncated by hivewire
	Lines    int       `json:"lines"`
	Err      bool      `json:"err,omitempty"`
	Overflow *Overflow `json:"overflow,omitempty"`
}

// Size approximates the memory cost of an event for ring-buffer accounting.
func (e Event) Size() int64 {
	return int64(len(e.Header) + len(e.Body) + 64)
}
