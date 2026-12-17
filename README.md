<p align="center">
  <img src="internal/web/hivewire-logo.png" alt="hivewire" width="420">
</p>

Live, raw view of what your **Claude Code**, **Codex**, **OpenCode**, **omp** and
**Antigravity** subagents — plus Claude Code's **background Bash tasks** and **omp's daemons** —
are doing, four panes at a time, in a terminal UI and a LAN-reachable web page,
from one binary.

Existing agent dashboards are hook-fed event feeds. Hooks only carry tool names and
tool results, so they structurally cannot show assistant text, reasoning, or token
usage. hivewire instead reads the history all three CLIs already keep, which contains
everything — and needs no configuration in any of them to do it.


## Run it

```sh
go build -o hivewire .
./hivewire                    # TUI + web on 0.0.0.0:8787
./hivewire --tui=false        # web only (headless box)
./hivewire --web=false        # terminal only
```

Then open `http://<this-host>:8787/` from any machine on the LAN.

Add `?session=<claude session id>` to the URL to see only the subagents and background
tasks of one Claude Code session.

### Embedding

Other Go programs can run hivewire in-process and serve its UI under any path (the UI
uses relative URLs). [swarmroom](https://github.com/jthunderbird/swarmroom) does this:

```go
svc, err := service.Start(ctx, nil) // same flags as the hivewire binary
mux.Handle("/hivewire/", http.StripPrefix("/hivewire", svc.Handler()))
defer svc.Close()
```

New subagents appear automatically. Transcripts that already existed when hivewire
started are indexed for the history browser but never take a live pane, so launching
it does not replay everything you have ever run — unless one of them writes another
line, which proves it is a running agent rather than history, and it takes a pane
from that point on. Launching hivewire while agents are already working is the
normal case, and an agent that was mid-tool-call looks exactly like history by
timestamp alone.

## Pane details

| Field | Claude | Codex | OpenCode | omp |
|---|---|---|---|---|
| status dot | green live · gray done · red error | same | same | same |
| provider · model | `message.model` | `turn_context.model` | `session.model` | `resolvedModel` |
| agent | `agentType` | `basename(agent_path)` + nickname | `session.agent` | `session_init.agent` + job id |
| title | Task `description` | first task message | `session.title` | hub job label, else the task |
| depth | `spawnDepth` | `thread_spawn.depth` | parent chain length | artifacts-directory nesting |
| tokens | summed `usage` | `token_count` totals + context-window % | `session.tokens_*` | summed `usage` |
| tools, elapsed | derived | derived | derived | derived |
| context | `cwd`, git branch, `sessionKind`, `effort` | `cwd`, sandbox policy, approval mode, reasoning effort | `session.directory`, CLI version | `cwd`, thinking level |

Only Codex reports the model's context window, so the token figure reads
`12.4k tok (34% ctx)` there and `12.4k tok (ctx --)` everywhere else rather than
implying a window nobody published.

**Claude Code background Bash tasks** and **omp daemons** are a different animal
from the four above: no model, no reasoning, no structured events — just a shell
command's raw stdout/stderr. A pane shows `bash (<task id>)` or
`bash (<daemon name>)` instead of an agent name, its "tool call" is the launched
command, its tokens read `-`, and its title is the command's own description (or
the command itself). Everything else — status dot, elapsed time, folding,
history — works exactly the same as any other source.

### TUI

<p align="center">
  <img src="img/tui.png" alt="hivewire" width="842">
</p>

### GUI

<p align="center">
  <img src="img/gui.png" alt="hivewire" width="842">
</p>

## Where the data comes from

No hooks, no config changes to any of the CLIs, nothing to install in them.

**Claude Code** writes one dedicated JSONL per subagent:

```
~/.claude/projects/<slug>/<session>/subagents/agent-<id>.jsonl
~/.claude/projects/<slug>/<session>/subagents/agent-<id>.meta.json   ← agentType, description, toolUseId, spawnDepth
```

Completion is read from the parent transcript (`~/.claude/projects/<slug>/<session>.jsonl`),
whose `tool_result` for that `toolUseId` says exactly when the agent finished and
whether it errored — more reliable than an idle timer.

**Codex** writes one rollout JSONL per thread:

```
~/.codex/sessions/YYYY/MM/DD/rollout-<ts>-<thread id>.jsonl
```

A subagent is a thread whose `session_meta` has `thread_source == "subagent"`; that
same first line carries `parent_thread_id`, `depth`, `agent_path` and `agent_nickname`.
Completion comes from the rollout's `task_complete` event. (`thread_spawn_edges.status`
in `~/.codex/state_5.sqlite` stays `"open"` after completion, so it is not used.)

**OpenCode** keeps no per-subagent transcript. Everything lives in its SQLite
database:

```
~/.local/share/opencode/opencode.db      # session, message, part tables
```

A subagent is a session with a non-empty `parent_id`. hivewire opens the database
read-only (`mode=ro`, `query_only`, pure-Go driver — no CGO, no `sqlite3` binary,
never a migration) and follows each child session with a cursor over `time_updated`.
Rows mutate in place as a turn runs, so a tool part is streamed as an invocation when
it first appears and as a result once it completes. Completion comes from the newest
message's `finish` and `time.completed`, with the same idle timer as a fallback.
Because text and reasoning are persisted per completed part rather than per token,
OpenCode output appears at part boundaries, not character by character.

**Antigravity** (`agy`) lists every conversation in a SQLite database:

```
~/.gemini/antigravity-cli/conversation_summaries.db                        # conversation_summaries table
~/.gemini/antigravity-cli/brain/<id>/.system_generated/logs/transcript.jsonl
```

A subagent is a row with a `parent_conversation_id` (or `nesting_depth` above 0).
The same row says whether it is working (`status` `CASCADE_RUN_STATUS_RUNNING` or
`BUSY`, or `not_fully_idle`), so no idle timer is needed; `killed` shows as an error.
The database is read read-only, every two seconds. Its transcript's schema is not
documented: steps are read for `source`, `type`, `content`, `thinking` and
`tool_calls`, every field optional, and a subagent still shows from its row when its
transcript says nothing.

### Background work in the other harnesses

Only Claude Code and omp manage background processes in a way hivewire can see.
omp is not wired up yet; the rest is recorded here so the gap is a decision
rather than an oversight.

| | mechanism | on disk | streamable |
|---|---|---|---|
| **Claude Code** | `run_in_background` Bash, Ctrl+B, or an auto-backgrounded timeout | `tasks/<id>.output` beside the transcript | yes, line by line — **supported** |
| **omp** | daemons (`hub op:"start"`) | `~/.omp/run/daemons/<hash>/daemons/<name>/{meta.json,output.log}` | yes, line by line — **supported** |
| **omp** | async bash jobs (`bash` with `async:true` → `bg_N`) | parent transcript only | no: output arrives whole, at completion |
| **Codex** | `exec_command` cells, polled with `wait({cell_id})` | parent rollout only, as tool-call output | only what the model itself polls for |
| **OpenCode** | none — its bash tool tells the model to use `&` | nothing | no |

The three unsupported rows are not oversights. An omp async bash job publishes
nothing while it runs — its output appears whole, at completion, in the parent's
hub result — so a pane would show a launch line and then a wall of text. A Codex
cell is only ever as fresh as the model's last `wait` call, and its session is
torn down at the end of the turn; upstream is
[still designing](https://github.com/openai/codex/issues/32188) an event-driven
wakeup, and this is worth revisiting when that lands. OpenCode has no managed
background execution at all — its bash tool's own prompt tells the model to use a
bare `&` — and the
[`run_in_background` proposal](https://github.com/anomalyco/opencode/issues/24885)
was closed without landing.

**omp** writes one JSONL per session, and a subagent's transcript lives in the
artifacts directory named after its parent's session file:

```
~/.omp/agent/sessions/<bucket>/<ts>_<sessionId>.jsonl        ← parent session
~/.omp/agent/sessions/<bucket>/<ts>_<sessionId>/<id>.jsonl   ← subagent
```

An omp subagent transcript is self-describing: its `session_init` line carries the
agent type, the resolved model and the entire task it was handed, so no parent read
is needed for metadata. Completion is read from the hidden `yield` tool every
subagent must finish through, and from the parent's settled hub job — which also
supplies the one-line label omp generates for the run.

**omp daemons** — long-running named processes started with the hub tool's
`start` operation (`{"op":"start","name":"devserver","application":"bash",...}`).
Alone among the sources, a daemon needs no transcript reading at all:

```
~/.omp/run/daemons/<workspace>/daemons/<name>/meta.json    ← spec + lifecycle
~/.omp/run/daemons/<workspace>/daemons/<name>/output.log   ← raw stdout/stderr, tailed line by line
```

`meta.json` carries the command, the working directory, the state
(`starting`/`running`/`ready`/`restarting`/`stopping`/`stopped`/`exited`/`failed`),
the exit code and the restart count, and omp rewrites it as the daemon moves
between them — so status is read rather than guessed, and there is no idle
fallback here at all: a dev server that sits quiet for an hour is still running,
and the state file says so. `daemon.owner` is the session id of the omp agent
that started it, which is exactly the native id the `omp` provider registers, so
a daemon names its launcher for free. Output is usually a PTY, so it arrives with
ANSI colour already handled. A restart is announced in the pane, because
`output.log` is rewritten from the top and the stream is about to repeat itself.

**Claude Code background Bash tasks** — commands launched with the Bash tool's
`run_in_background` flag, moved to the background with Ctrl+B, or auto-backgrounded
after hitting their own timeout — have no dedicated transcript at all. hivewire
instead reads the same session (and subagent) transcripts `claudecode` already
tails, for three things that always appear together there: the `tool_use` naming
the command, its `tool_result` receipt (a launch notice, not a completion, whose
structured `backgroundTaskId` and embedded path name the raw output file), and
later a `<task-notification>` block giving the final status:

```
~/.claude/projects/<slug>/<session>.jsonl                        ← launch + receipt + notification
/tmp/claude-<uid>/<slug>/<session>/tasks/<task id>.output         ← raw stdout/stderr, tailed line by line
```

Claude Code's `Monitor`/`TaskStop` condition-watcher and its remote-agent cloud
review use the same short task-id shape and even land in the same `tasks/`
directory, but neither is a background *Bash* task, and neither is picked up.

Adding a provider means implementing `provider.Provider` — discover agents, emit
`model.Agent` + `model.Event`.

## Nesting

A subagent can spawn subagents. hivewire records how deep a run sat in the spawn
tree and, when the thing that spawned it is itself an agent hivewire tracks, names
it: a pane reads `d2 · in Explore (Lead)` instead of only `d2`, and the same note
appears on the history row. A run spawned directly by a top-level session shows its
depth alone, because there is no agent to name.

Depth comes from `spawnDepth` (Claude), `thread_spawn.depth` (Codex), the
`parent_id` chain (OpenCode), artifacts-directory nesting (omp), and one level
below the launching transcript's own depth (background Bash). For Claude the
spawning agent is matched through the `Task` tool_use id its parent recorded, so a
nested run points at the agent that launched it rather than at the session.

A parent does not have to be the same kind of thing as its child: a background
Bash task is launched by a `claude` session or subagent, never by another
`claude-background` task, so it records which provider owns its parent and is
resolved in that namespace. A task a subagent backgrounded reads
`d3 · in Explore`.

## Nothing is truncated

Measured across ~950 real tool results on a working box: p50 375 B, p90 2.5 KB,
p99 13 KB, max 45 KB — because both CLIs already cap tool output before writing it.
hivewire therefore stores every event whole; the per-agent ring buffer (default 8 MB)
exists only as a runaway guard, and if it ever wraps it logs an error and marks the
pane title bar so the loss is never silent.

Long bodies are *folded*, not cut: click a header to expand. Folding triggers on
size as well as line count, in both UIs — a 140 KB tool result that arrives as a
single line has `Lines == 1` and would otherwise be pasted straight into a pane.
When the CLI itself truncated something, the transcript names the overflow file
on disk, and hivewire shows a **load full output** button that reads the real
bytes back.

The terminal renderer additionally caps what it *draws* (500 lines per expanded
body, 4000 per pane) and caches each pane's wrapped lines until something
changes. The web UI appends only the events a pane has not shown yet, so a busy
agent costs one render per event rather than one render of the whole buffer per
frame — and anything you had expanded, including loaded overflow output, stays
expanded. Both ends also bound their own copy of a buffer at 5000 events per
agent, matching the hub's ring budget; without that only the hub's copy was
capped and the viewers grew until they died.

Bodies that carry raw ANSI SGR colour codes (common in shell/tool output — think
`make`, `kubectl`, or a colourised test runner) are rendered in colour rather than
shown as literal escape bytes, in both the TUI and the web UI. When a line's own
colour is present it takes priority over hivewire's kind-based colouring for that
line, so a red `[FAIL]` a tool printed isn't overridden by, say, the green
normally used for tool results.

## Controls

Mouse and keyboard both work, everywhere.

| | TUI | Web |
|---|---|---|
| resize panes | drag a gutter, or `ctrl+←→↑↓` | drag a gutter |
| focus a pane | click, `1`-`4`, `tab` | — |
| expand a block | click its header, or `e` for all | click its header |
| scroll | wheel, `↑↓`/`jk`, `pgup`/`pgdn`, `g`/`G` | wheel |
| zoom a pane | `z` | the `⤢` in a pane header |
| reset layout | `r` | reset layout button |
| history | — | history button |
| quit | `q` | — |

Zooming fills the grid with one pane. In the browser it is the `⤢` in that
pane's header, which becomes `⤡` to come back — every pane has one, including an
idle one, so a slot whose agent goes away while zoomed still has a way out.
Retracting restores the layout that was on screen rather than resetting it,
because zoom only ever changes what is displayed and never writes the stored
proportions.

Pane proportions persist: `~/.local/state/hivewire/layout.json` for the TUI,
`localStorage` for the browser. The TUI status bar shows the web UI's URL
alongside the live/seen counts and the key hints.

The browser can also **ding when an agent goes live**, so a run that starts
while you are working elsewhere does not go unnoticed — catching an agent going
astray early is worth nothing if you find out an hour later. It fires for a
brand-new agent and for one that was settled and has picked its work back up,
never for the agents already running when you loaded the page.

The `ding` control in the header is three fused buttons, one active:

| | sounds when |
|---|---|
| `off` | never — the default |
| `hidden` | this tab is in the background, or the window is minimised |
| `unfocused` | …and also whenever this window simply is not the focused one |

`hidden` is the honest one: a hivewire window sitting visible on a second
monitor stays quiet while you type elsewhere. It is also the one that can miss a
ding, because browsers do not report a window being covered by another
application — `unfocused` trades a few sounds you did not need for never missing
one. `--notify=hidden|unfocused` sets the default; each viewer's own choice is
kept in their browser and wins over it, so everyone on the LAN gets their own.

The sound is a short rising buzz synthesized with WebAudio — no audio file, no
licence, and every parameter is one edit away in `app.js`. Browsers refuse to
play audio until the page has seen some user interaction, so with `--notify` set
and a page nobody has touched, the very first ding can be dropped; clicking the
control (or anything else on the page) arms it for good, and granting the origin
sound in the browser's site settings removes the gate entirely.

The browser tab is named for how many agents are running — `hivewire (3 agents)`,
or plain `hivewire` when nothing is — so a glance at the tab strip answers "is
anything still working?" without switching to it. The count is every live agent,
the same figure the header pill shows, including any waiting for a pane.

## Slots

Four fixed slots. A finished agent keeps its pane until a new agent needs one, at
which point the oldest *finished* pane is recycled. A live agent is never evicted —
if all four are live, the newcomer waits in the pending strip and takes the first
slot to free up. Focusing a waiting agent into an occupied pane sends the agent it
displaced to the back of the strip rather than dropping it.

Four is the layout, not a preference: both UIs are a two-by-two grid. `slots` is
clamped to it, with a line in the log, because handing out slots nothing draws
would make the surplus agents disappear instead of queue.

## Done means done, until it isn't

A run hivewire has settled can start again, and every source has its own way of
doing it: an omp subagent yields and is resumed, Claude Code fires a
task-notification *each time* a background agent stops, Codex retries a stream
error rather than ending on it, and any of them can go quiet for longer than
`idle_done_sec` in the middle of a long tool call. When a settled agent's own
transcript starts arriving again, hivewire puts it back to LIVE and drops
whatever completion record settled it. Otherwise the events stream into a grey
pane and the colour lies.

What counts as "arriving again" is the *content* of what was written, never the
fact that bytes appeared. Harnesses keep writing bookkeeping into the same file
long after a run is over — omp appends a `session_exit` when it reaps a yielded
session exactly seven minutes later, and both Codex and Claude Code emit record
types that parse to nothing. Reading any of those as activity would put a
finished agent back on screen for a full `idle_done_sec`, which is a worse lie
than the one this fixes.

## Status is the whole panel

A coloured dot is too easy to miss across four panes, so state drives everything:
the web pane's background, header bar and border all shift together (green live /
grey done / red errored) behind a spelled-out `LIVE` / `DONE` / `ERROR` chip. The
TUI does the same with a filled title bar and a coloured rail down the left of the
pane body. In a narrow pane the title is shed before the status or the
dropped-events warning — those two never go silent.

## History

Every CLI keeps its own history indefinitely, so hivewire copies nothing. The
history browser is an index (`~/.local/state/hivewire/index.json`, rebuildable) over
records that already exist, and replay re-reads the original transcript — or, for
OpenCode, the original database rows.

The search box queries the server, so it matches **every** indexed run rather than
the page on screen, and every whitespace-separated term must match. Fields
searched: title, prompt, agent name and nickname, model, provider, cwd, status.
Results page 50 at a time behind a **view more** button.

Prompts are indexed even for runs that predate hivewire: discovery sniffs the head
of each pre-existing transcript (bounded to 200 lines) — or, for OpenCode, reads
each pre-existing child session once — purely to recover the prompt and model,
without streaming any of it into a pane.

**Codex caveat.** For a subagent spawned from an interactive codex session, the
task it was handed is encrypted in the rollout — only a routing envelope naming
the agent is plaintext, and the parent thread has no plaintext copy either. Such
runs are searchable by agent name, model and cwd, but not by prompt. Everything
the subagent *does* — tool calls, outputs, its messages — is plaintext and streams
normally. Subagents forked by `codex exec` inherit the parent's prompt, which is
indexed.

A task that is *stopped* rather than allowed to finish gets no
`<task-notification>` at all — the only trace is a final `[killed]` line the
harness appends to the output file. hivewire treats that as the completion,
marking the task errored the way a killed subagent already reads. Only the last
line counts, so a command that merely prints `[killed]` mid-run keeps going, and
a real notification still outranks the marker. Without this the pane stayed
green for the full `idle_done_sec` after the command was already dead.

**Claude Code background Bash caveat.** Unlike the other four sources, a task's raw
output file lives under `/tmp`, not `~/.claude`, and Claude Code does not promise to
keep it forever — replaying a very old backlog entry can fail if the file is gone.
The session transcript itself (command, description, status) is permanent and
always searchable; only the output body is at risk.

Codex reasoning is encrypted unless summaries are enabled. hivewire already
renders reasoning as its own event kind, so turning them on makes it visible:

```sh
codex -c model_reasoning_summary=auto   # auto | concise | detailed | none
```

## Configuration

Flags override `~/.config/hivewire/config.toml` (or `$HIVEWIRE_CONFIG`):

```toml
slots        = 4
web          = true
tui          = true
addr         = "0.0.0.0"
port         = 8787
buffer_bytes = 8388608
poll_ms      = 250
idle_done_sec = 300      # fallback only; real completion comes from the transcripts
claude_root  = "~/.claude/projects"
codex_root   = "~/.codex/sessions"
opencode_db  = "~/.local/share/opencode/opencode.db"
omp_root     = "~/.omp/agent/sessions"
omp_daemon_root = "~/.omp/run/daemons"
notify       = "off"     # off | hidden | unfocused — web UI notification sound
state_dir    = "~/.local/state/hivewire"
```

## Security

The web server binds `0.0.0.0` with **no authentication and open CORS**, by design —
it is meant to be opened from another machine on your LAN. Anyone who can reach the
port can read your agent transcripts, including prompts, file contents, and anything
an agent printed. Run it on a trusted network only. Overflow-file reads are confined
to the configured transcript roots, with symlinks resolved before the check.

omp's daemon directory is read but never exposed as an overflow root: hivewire
reads `output.log` itself when replaying, and the tree also holds a broker token.

hivewire never writes to the OpenCode database: it is opened read-only with
`query_only` set, and a missing database is simply no OpenCode agents rather than an
error. Only the `tool-output` directory beside the database is an allowed
overflow root — the database's own directory is not, because it also holds
`auth.json`. omp gets no overflow root at all: it never truncates a tool result to a
separate file, and its data directory holds a credential database.
