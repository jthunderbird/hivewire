// hivewire web UI: one SSE stream in, four live panes out.
'use strict';

const state = {
  agents: new Map(),   // id -> agent
  buffers: new Map(),  // id -> events[]
  slots: [],
  pending: [],
  expanded: new Set(), // event seqs the user opened
};

const COLLAPSE_LINES = 40;   // bodies longer than this start folded
const COLLAPSE_BYTES = 4096; // …or bigger than this, however few lines it is
const MAX_EVENTS = 5000;     // client-side buffer cap, per agent

// humanBytes sizes a body for the header hint. JavaScript string length counts
// UTF-16 units rather than bytes, which is exact for the ASCII that dominates
// tool output and close enough everywhere else — this only picks a label.
const humanBytes = (n) =>
  n >= 1 << 20 ? (n / (1 << 20)).toFixed(1) + ' MB'
  : n >= 1 << 10 ? (n / (1 << 10)).toFixed(1) + ' KB'
  : n + ' B';

// ---------------------------------------------------------------- utilities

const el = (tag, cls, text) => {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined) n.textContent = text;
  return n;
};

const clock = (iso) => {
  const d = new Date(iso);
  return isNaN(d) ? '' : d.toTimeString().slice(0, 8);
};

const tokens = (t) => {
  if (!t || !t.total) return '';
  const k = (n) => (n >= 1000 ? (n / 1000).toFixed(1) + 'k' : String(n));
  let s = k(t.total) + ' tok';
  // Only Codex reports the model's context window; say so rather than implying
  // a full window or an empty one.
  s += t.context_window
    ? ` (${Math.round((t.total / t.context_window) * 100)}% ctx)`
    : ' (ctx --)';
  return s;
};

// nesting describes where an agent sits in the spawn tree: depth alone for a
// subagent of a session, and the spawning agent's name when it was nested by
// another subagent.
const nesting = (a) => {
  if (!a.depth) return '';
  return a.parentLabel ? `d${a.depth} · nested in ${a.parentLabel}` : 'd' + a.depth;
};

const elapsed = (a) => {
  const start = new Date(a.started).getTime();
  const end = a.status === 'live' ? Date.now() : new Date(a.updated).getTime();
  if (!start || !end || end < start) return '';
  const s = Math.round((end - start) / 1000);
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m${String(s % 60).padStart(2, '0')}s`;
};

// ------------------------------------------------------------------ layout
// Three gutters give VS Code-style resizing: one vertical split between the
// columns, and an independent horizontal split inside each column.

const LAYOUT_KEY = 'hivewire.layout';
const DEFAULT_LAYOUT = { 'col-left': 50, 'row-left': 50, 'row-right': 50 };

function applyLayout(l) {
  const root = document.documentElement.style;
  root.setProperty('--col-left', l['col-left'] + '%');
  root.setProperty('--row-left', l['row-left'] + '%');
  root.setProperty('--row-right', l['row-right'] + '%');
}

function loadLayout() {
  try {
    return Object.assign({}, DEFAULT_LAYOUT, JSON.parse(localStorage.getItem(LAYOUT_KEY) || '{}'));
  } catch {
    return Object.assign({}, DEFAULT_LAYOUT);
  }
}

let layout = loadLayout();
applyLayout(layout);

function initGutters() {
  const grid = document.getElementById('grid');
  document.querySelectorAll('.gutter').forEach((g) => {
    g.addEventListener('pointerdown', (ev) => {
      ev.preventDefault();
      g.setPointerCapture(ev.pointerId);
      g.classList.add('dragging');

      const which = g.dataset.gutter;
      const move = (e) => {
        let pct;
        if (which === 'main') {
          const r = grid.getBoundingClientRect();
          pct = ((e.clientX - r.left) / r.width) * 100;
          layout['col-left'] = clamp(pct);
        } else {
          const col = g.parentElement.getBoundingClientRect();
          pct = ((e.clientY - col.top) / col.height) * 100;
          layout[which === 'left' ? 'row-left' : 'row-right'] = clamp(pct);
        }
        applyLayout(layout);
      };
      const up = () => {
        g.classList.remove('dragging');
        g.removeEventListener('pointermove', move);
        g.removeEventListener('pointerup', up);
        localStorage.setItem(LAYOUT_KEY, JSON.stringify(layout));
      };
      g.addEventListener('pointermove', move);
      g.addEventListener('pointerup', up);
    });
  });
}

const clamp = (pct) => Math.min(88, Math.max(12, pct));

// ------------------------------------------------------------------ notify
// A sound when an agent goes live, so a run that starts while you are working
// elsewhere does not go unnoticed. The point of hivewire is to catch an agent
// going astray early, which is worth nothing if you find out an hour later.

const NOTIFY_KEY = 'hivewire.notify';
const NOTIFY_MODES = ['off', 'hidden', 'unfocused'];

// The exact buzz-rise voice: a short sawtooth that climbs in pitch with a
// wingbeat flutter over it. Synthesized rather than shipped as a file — no
// bytes in the binary, no licence, and every number here is one edit away.
const DING = { wave: 'sawtooth', f0: 150, f1: 260, dur: 0.22, vrate: 30, vdepth: 6, gain: 0.09 };

// Two agents appearing together must not stack into one muddy noise.
const DING_COOLDOWN_MS = 2000;

// notify starts off until the server's default arrives, so nothing can sound
// before we know whether it should.
let notifyMode = 'off';
let lastDing = 0;
let audio = null;

function audioContext() {
  const AC = window.AudioContext || window.webkitAudioContext;
  if (!AC) return null;
  if (!audio) audio = new AC();
  return audio;
}

// armAudio resumes the context if a browser suspended it.
//
// Audio may not start without a user gesture, and a dashboard is something you
// watch rather than click, so the context is very often suspended. Clicking a
// notify segment is itself a gesture and unlocks it — but the launch flag
// cannot manufacture one, so any interaction anywhere on the page is taken as
// permission too. Only a page nobody has touched at all can miss a ding.
function armAudio() {
  const ctx = audioContext();
  if (ctx && ctx.state === 'suspended') ctx.resume().catch(() => {});
}

function ding() {
  const ctx = audioContext();
  if (!ctx) return;
  armAudio();

  const t0 = ctx.currentTime;
  const osc = ctx.createOscillator();
  const amp = ctx.createGain();

  osc.type = DING.wave;
  osc.frequency.setValueAtTime(DING.f0, t0);
  osc.frequency.exponentialRampToValueAtTime(DING.f1, t0 + DING.dur);

  // The wingbeat. Depth is a share of the starting pitch so the wobble stays
  // proportionate if the voice is ever retuned.
  const lfo = ctx.createOscillator();
  const depth = ctx.createGain();
  lfo.frequency.value = DING.vrate;
  depth.gain.value = DING.f0 * (DING.vdepth / 100);
  lfo.connect(depth).connect(osc.frequency);
  lfo.start(t0);
  lfo.stop(t0 + DING.dur);

  // An exponential ramp cannot reach zero, so the tail lands just above it and
  // the oscillator is stopped after; cutting the gain outright would click.
  amp.gain.setValueAtTime(0.0001, t0);
  amp.gain.exponentialRampToValueAtTime(DING.gain, t0 + 0.012);
  amp.gain.exponentialRampToValueAtTime(0.0001, t0 + DING.dur);

  osc.connect(amp).connect(ctx.destination);
  osc.start(t0);
  osc.stop(t0 + DING.dur + 0.02);
}

// away reports whether the viewer is somewhere else, which is the only time a
// sound is welcome.
//
// document.hidden covers a backgrounded tab and a minimised window, but not a
// window sitting behind another application — browsers do not report occlusion.
// "unfocused" trades a few dings you did not need for never missing one.
function away() {
  if (document.hidden) return true;
  return notifyMode === 'unfocused' && !document.hasFocus();
}

function maybeDing() {
  if (notifyMode === 'off' || !away()) return;
  const now = Date.now();
  if (now - lastDing < DING_COOLDOWN_MS) return;
  lastDing = now;
  ding();
}

function setNotifyMode(mode, persist) {
  notifyMode = NOTIFY_MODES.includes(mode) ? mode : 'off';
  for (const b of document.querySelectorAll('#notify button')) {
    b.classList.toggle('on', b.dataset.mode === notifyMode);
  }
  if (persist) {
    try { localStorage.setItem(NOTIFY_KEY, notifyMode); } catch { /* private mode */ }
  }
}

function initNotify() {
  for (const b of document.querySelectorAll('#notify button')) {
    b.addEventListener('click', () => {
      // The click is the gesture that lets audio play at all, so take it.
      armAudio();
      setNotifyMode(b.dataset.mode, true);
    });
  }

  let stored = null;
  try { stored = localStorage.getItem(NOTIFY_KEY); } catch { /* private mode */ }
  if (stored) {
    setNotifyMode(stored, false);
    return;
  }
  // No choice of their own yet, so start from whatever hivewire was launched
  // with. Their first click on the control overrides it from then on.
  fetch('api/config')
    .then((r) => r.json())
    .then((c) => setNotifyMode(c.notify, false))
    .catch(() => setNotifyMode('off', false));
}

// Any interaction is taken as permission to play audio later.
for (const ev of ['pointerdown', 'keydown', 'visibilitychange']) {
  document.addEventListener(ev, armAudio, { passive: true });
}

// -------------------------------------------------------------------- ansi
// Tool and shell output is often colour-coded (make, kubectl, colored test
// runners, gspcli, …). Bodies keep those raw SGR escape codes verbatim, like
// everything else hivewire never touches, so this turns them into <span>s
// instead of the browser showing the escape bytes as literal text.

const hasANSI = (s) => !!s && s.indexOf('\x1b[') !== -1;

// A GitHub Dark terminal palette, so ANSI colours read consistently with the
// rest of hivewire's own (identically GitHub-Dark-derived) accent colours.
const ANSI_FG = ['#484f58', '#ff7b72', '#3fb950', '#d29922', '#58a6ff', '#bc8cff', '#39c5cf', '#b1bac4'];
const ANSI_BRIGHT = ['#6e7681', '#ffa198', '#56d364', '#e3b341', '#79c0ff', '#d2a8ff', '#56d4dd', '#f0f6fc'];

function ansi256(n) {
  if (n < 8) return ANSI_FG[n];
  if (n < 16) return ANSI_BRIGHT[n - 8];
  if (n < 232) {
    n -= 16;
    const lvl = (v) => (v === 0 ? 0 : v * 40 + 55);
    return `rgb(${lvl(Math.floor(n / 36))},${lvl(Math.floor((n / 6) % 6))},${lvl(n % 6)})`;
  }
  const v = (n - 232) * 10 + 8;
  return `rgb(${v},${v},${v})`;
}

// extendedColor reads the 256-colour (38;5;N) or truecolor (38;2;R;G;B) form
// that can follow a 38/48 code, returning the CSS colour and how many extra
// codes it consumed.
function extendedColor(codes, i) {
  if (codes[i] === 5 && codes[i + 1] !== undefined) return [ansi256(codes[i + 1]), 2];
  if (codes[i] === 2 && codes[i + 3] !== undefined) return [`rgb(${codes[i + 1]},${codes[i + 2]},${codes[i + 3]})`, 4];
  return [null, 0];
}

function applySGR(s, codes) {
  for (let i = 0; i < codes.length; i++) {
    const c = codes[i];
    if (c === 0) Object.keys(s).forEach((k) => delete s[k]);
    else if (c === 1) s.bold = true;
    else if (c === 2) s.dim = true;
    else if (c === 3) s.italic = true;
    else if (c === 4) s.underline = true;
    else if (c === 7) s.inverse = true;
    else if (c === 9) s.strike = true;
    else if (c === 22) { delete s.bold; delete s.dim; }
    else if (c === 23) delete s.italic;
    else if (c === 24) delete s.underline;
    else if (c === 27) delete s.inverse;
    else if (c === 29) delete s.strike;
    else if (c >= 30 && c <= 37) s.fg = ANSI_FG[c - 30];
    else if (c === 38) { const [color, n] = extendedColor(codes, i + 1); if (color) s.fg = color; i += n; }
    else if (c === 39) delete s.fg;
    else if (c >= 40 && c <= 47) s.bg = ANSI_FG[c - 40];
    else if (c === 48) { const [color, n] = extendedColor(codes, i + 1); if (color) s.bg = color; i += n; }
    else if (c === 49) delete s.bg;
    else if (c >= 90 && c <= 97) s.fg = ANSI_BRIGHT[c - 90];
    else if (c >= 100 && c <= 107) s.bg = ANSI_BRIGHT[c - 100];
  }
}

function sgrStyle(s) {
  let fg = s.fg, bg = s.bg;
  if (s.inverse) [fg, bg] = [bg || 'var(--bg)', fg || 'var(--fg)'];
  const decl = [];
  if (fg) decl.push(`color:${fg}`);
  if (bg) decl.push(`background:${bg}`);
  if (s.bold) decl.push('font-weight:700');
  if (s.dim) decl.push('opacity:.65');
  if (s.italic) decl.push('font-style:italic');
  if (s.underline && s.strike) decl.push('text-decoration:underline line-through');
  else if (s.underline) decl.push('text-decoration:underline');
  else if (s.strike) decl.push('text-decoration:line-through');
  return decl.join(';');
}

const escapeHTML = (s) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');

// ANSI_RE matches an SGR sequence (captured) or any other CSI/OSC escape,
// which is dropped rather than shown — cursor moves and the like mean
// nothing once stdout has already been captured into a static transcript.
const ANSI_RE = /\x1b\[([0-9;]*)m|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-9;?]*[A-Za-z]/g;

// ansiToHTML converts a string carrying raw SGR escape codes into HTML with
// equivalent <span> runs. Only used when hasANSI already found an escape
// byte, so plain output keeps the cheaper textContent path.
function ansiToHTML(text) {
  let out = '';
  let cur = {};
  let last = 0;
  const flush = (chunk) => {
    if (!chunk) return;
    const style = sgrStyle(cur);
    out += style ? `<span style="${style}">${escapeHTML(chunk)}</span>` : escapeHTML(chunk);
  };

  ANSI_RE.lastIndex = 0;
  let m;
  while ((m = ANSI_RE.exec(text))) {
    flush(text.slice(last, m.index));
    last = ANSI_RE.lastIndex;
    if (m[1] !== undefined) applySGR(cur, m[1] === '' ? [0] : m[1].split(';').map(Number));
  }
  flush(text.slice(last));
  return out;
}

// setBody fills a <pre> with text, rendering ANSI colour codes as HTML when
// present instead of the safe-but-plain textContent path.
function setBody(pre, text) {
  if (hasANSI(text)) pre.innerHTML = ansiToHTML(text);
  else pre.textContent = text;
}

// ------------------------------------------------------------------ render
//
// Panes are updated in place. A busy agent emits several frames a second and
// its buffer only grows, so rebuilding a pane from its whole buffer on every
// frame is quadratic: it pegs the browser within minutes and throws away
// whatever the viewer had open, including overflow output they had loaded. Only
// the head — which carries the status chip and the elapsed time — is cheap
// enough to redraw, and the body only ever gets the events it has not seen.

// PANE_COUNT follows the markup rather than a constant, so the grid and the
// renderer cannot disagree about how many slots exist.
const PANE_COUNT = document.querySelectorAll('.pane').length;

// panes maps a slot index to its live DOM and how much of the agent's buffer is
// already on screen.
const panes = new Map(); // slot -> {id, count, head, body, pane}

// ?session=<id> narrows the grid to one Claude Code session's agents (an app that
// embeds hivewire next to that session uses it). Without it the server's own slot
// assignment is shown, exactly as before.
const SESSION = new URLSearchParams(typeof location === 'undefined' ? '' : location.search).get('session') || '';
const ownSlots = [];

// sessionOf walks an agent's parent chain up to the session that started it.
function sessionOf(a) {
  let cur = a;
  for (let i = 0; i < 16 && cur; i++) {
    if (!cur.parent) return cur.nativeId;
    const p = state.agents.get((cur.parentProvider || cur.provider) + ':' + cur.parent);
    if (!p) return cur.parent;
    cur = p;
  }
  return '';
}

// slotIds is the agent shown in each pane. With a session filter the panes are
// filled locally: an agent keeps its pane while it exists, empty panes take the
// newest agents, and a finished agent gives its pane up to a live one waiting.
function slotIds() {
  if (!SESSION) return state.slots;
  const mine = [...state.agents.values()].filter((a) => sessionOf(a) === SESSION);
  const ids = new Set(mine.map((a) => a.id));
  for (let i = 0; i < PANE_COUNT; i++) if (ownSlots[i] && !ids.has(ownSlots[i])) ownSlots[i] = null;
  const placed = new Set(ownSlots.filter(Boolean));
  const rank = mine
    .filter((a) => !placed.has(a.id))
    .sort((a, b) => (b.status === 'live') - (a.status === 'live') || new Date(b.updated) - new Date(a.updated));
  for (let i = 0; i < PANE_COUNT; i++) if (!ownSlots[i] && rank.length) ownSlots[i] = rank.shift().id;
  for (let i = 0; i < PANE_COUNT && rank.length && rank[0].status === 'live'; i++) {
    const cur = state.agents.get(ownSlots[i]);
    if (cur && cur.status !== 'live') ownSlots[i] = rank.shift().id;
  }
  return Array.from({ length: PANE_COUNT }, (_, i) => ownSlots[i] || null);
}

// tabTitle names the browser tab after how many agents are running. It is the
// only part of hivewire visible when its window is not, so a glance at the tab
// strip answers "is anything still working?" without switching to it.
//
// The count is every live agent, matching the header's own "N live" pill rather
// than only the four with a pane — the two must never disagree.
const tabTitle = (n) =>
  n === 0 ? 'hivewire' : `hivewire (${n} agent${n === 1 ? '' : 's'})`;

// zoomedSlot is the slot currently filling the grid, or null.
//
// Zoom is a display state and nothing more. The column and row proportions in
// `layout` are never written to while zooming, so retracting restores exactly
// the layout that was on screen before rather than resetting it — which is also
// why it is not persisted: reloading into a zoomed pane would hide the rest of
// the grid with no explanation.
let zoomedSlot = null;

function applyZoom() {
  document.getElementById('grid').classList.toggle('zoomed', zoomedSlot !== null);
  // Cleared first: two panes share a column, and the second would otherwise
  // undo the marker the first just set.
  for (const c of document.querySelectorAll('.col')) c.classList.remove('zoom-col');
  for (const p of document.querySelectorAll('.pane')) {
    const on = zoomedSlot !== null && Number(p.dataset.slot) === zoomedSlot;
    p.classList.toggle('zoom', on);
    if (on && p.parentNode) p.parentNode.classList.add('zoom-col');
  }
}

function toggleZoom(slotIdx) {
  // Measured before the panes change size: a pane that was following its tail
  // should still be following it afterwards.
  const following = new Map();
  for (const [slot, view] of panes) {
    following.set(slot, view.body.scrollHeight - view.body.scrollTop - view.body.clientHeight < 40);
  }

  zoomedSlot = zoomedSlot === slotIdx ? null : slotIdx;
  applyZoom();

  for (const [slot, view] of panes) {
    fillHead(view.head, view.id ? state.agents.get(view.id) : null, slot);
    if (following.get(slot)) view.body.scrollTop = view.body.scrollHeight;
  }
}

// zoomButton is the only way in or out of zoom, so every pane gets one —
// including an idle one, or a slot whose agent went away while it was zoomed
// would leave the viewer with the rest of the grid hidden and no way back.
function zoomButton(slotIdx) {
  const on = zoomedSlot === slotIdx;
  const b = el('button', 'pane-zoom', on ? '⤡' : '⤢');
  b.type = 'button';
  b.title = on ? 'shrink back to the previous layout' : 'expand this pane to fill the window';
  b.setAttribute('aria-label', b.title);
  b.addEventListener('click', () => toggleZoom(slotIdx));
  return b;
}

function renderBar() {
  let agents = [...state.agents.values()];
  if (SESSION) agents = agents.filter((a) => sessionOf(a) === SESSION);
  const live = agents.filter((a) => a.status === 'live').length;
  document.getElementById('counts').textContent =
    `${live} live · ${agents.length} seen`;

  // renderBar runs once a second to keep elapsed times honest, but the count
  // changes far less often than the clock does; assigning unconditionally would
  // repaint the tab strip every tick for nothing.
  const title = tabTitle(live);
  if (document.title !== title) document.title = title;

  const p = document.getElementById('pending');
  if (state.pending.length && !SESSION) {
    p.classList.remove('hidden');
    p.textContent = `${state.pending.length} waiting for a slot`;
  } else {
    p.classList.add('hidden');
  }
}

// fillHead redraws one pane's header. Cheap enough to run every second, which
// is what keeps the elapsed time honest while an agent is thinking.
function fillHead(head, agent, slotIdx) {
  head.innerHTML = '';
  if (!agent) {
    head.appendChild(el('span', 'muted', `slot ${slotIdx + 1} — idle`));
    head.appendChild(zoomButton(slotIdx));
    return;
  }

  head.appendChild(el('span', 'status-chip', (agent.status || 'idle').toUpperCase()));
  head.appendChild(el('span', 'head-provider', `${agent.provider} · ${agent.model || '?'}`));
  head.appendChild(el('span', 'head-title', agentLabel(agent)));
  if (agent.title) head.appendChild(el('span', 'head-meta', `"${agent.title}"`));

  const meta = [];
  const nest = nesting(agent);
  if (nest) meta.push(nest);
  const tk = tokens(agent.tokens);
  if (tk) meta.push(tk);
  if (agent.toolCount) meta.push(agent.toolCount + ' tools');
  const el2 = elapsed(agent);
  if (el2) meta.push(el2);
  if (agent.sandbox) meta.push(agent.sandbox);
  if (agent.approval) meta.push('approval:' + agent.approval);
  if (agent.effort) meta.push('effort:' + agent.effort);
  if (agent.gitBranch) meta.push('⎇ ' + agent.gitBranch);
  if (agent.cwd) meta.push(agent.cwd);
  head.appendChild(el('span', 'head-meta', meta.join(' · ')));

  if (agent.dropped) {
    head.appendChild(el('span', 'head-warn',
      `⚠ ring buffer wrapped — ${agent.dropped} events dropped`));
  }
  head.appendChild(zoomButton(slotIdx));
}

// syncBody appends the events a pane has not shown yet, following the tail
// unless the viewer has scrolled up to read something.
function syncBody(view, id) {
  const events = state.buffers.get(id) || [];
  const atBottom = view.body.scrollHeight - view.body.scrollTop - view.body.clientHeight < 40;

  // A snapshot replaces the buffer wholesale rather than extending it.
  if (events.length < view.count) {
    view.body.innerHTML = '';
    view.count = 0;
  }
  if (!events.length) {
    if (!view.body.firstChild) view.body.appendChild(el('div', 'pane-empty', 'no output yet…'));
    return;
  }
  const empty = view.body.querySelector('.pane-empty');
  if (empty) empty.remove();

  for (let i = view.count; i < events.length; i++) {
    view.body.appendChild(renderEvent(events[i]));
  }
  view.count = events.length;
  if (atBottom) view.body.scrollTop = view.body.scrollHeight;
}

function renderPane(slotIdx) {
  const pane = document.querySelector(`.pane[data-slot="${slotIdx}"]`);
  if (!pane) return;
  const id = slotIds()[slotIdx];
  const agent = id ? state.agents.get(id) : null;

  let view = panes.get(slotIdx);
  if (!view || view.id !== id) {
    // A different agent owns the slot now, so this is the one time the pane is
    // built from scratch.
    pane.innerHTML = '';
    const head = el('div', 'pane-head');
    const body = el('div', 'pane-body');
    pane.appendChild(head);
    pane.appendChild(body);
    view = { id, count: 0, head, body, pane };
    panes.set(slotIdx, view);
  }

  pane.className = 'pane ' + (agent ? agent.status : '');
  applyZoom(); // className was just rewritten, taking the zoom marker with it
  fillHead(view.head, agent, slotIdx);
  if (!agent) {
    view.body.innerHTML = '';
    view.body.appendChild(el('div', 'pane-empty', SESSION ? 'no subagents from this session yet…' : 'waiting for a subagent…'));
    view.count = 0;
    return;
  }
  syncBody(view, id);
}

function agentLabel(a) {
  if (a.nickname && a.name) return `${a.name} (${a.nickname})`;
  return a.name || a.id;
}

function renderEvent(e) {
  const wrap = el('div', `ev ${e.kind}${e.err ? ' err' : ''}`);

  // Fold on size as well as line count: a single-line 140 KB tool result has
  // lines == 1 and would otherwise be pasted straight into the pane.
  const size = (e.body || '').length;
  const collapsible =
    (e.lines || 0) > COLLAPSE_LINES || size > COLLAPSE_BYTES || e.kind === 'tool_use';
  const open = state.expanded.has(e.seq) || (!collapsible && !!e.body);

  const head = el('div', 'ev-head');
  head.appendChild(el('span', 'ts', clock(e.ts) + ' '));
  if (collapsible) head.appendChild(el('span', 'chev', (open ? '▾ ' : '▸ ')));
  head.appendChild(el('span', 'kindtag', tag(e) + ' '));
  if (hasANSI(e.header)) {
    const h = el('span');
    h.innerHTML = ansiToHTML(e.header);
    head.appendChild(h);
  } else {
    head.appendChild(document.createTextNode(e.header || ''));
  }
  if ((e.lines || 0) > 1) head.appendChild(el('span', 'lines', `  (${e.lines} lines)`));
  else if (size > COLLAPSE_BYTES) head.appendChild(el('span', 'lines', `  (${humanBytes(size)})`));
  head.addEventListener('click', () => {
    if (state.expanded.has(e.seq)) state.expanded.delete(e.seq);
    else state.expanded.add(e.seq);
    const next = renderEvent(e);
    wrap.replaceWith(next);
  });
  wrap.appendChild(head);

  if (e.overflow) {
    const note = el('div', 'overflow-note');
    note.appendChild(el('span', null, `⚠ ${e.overflow.note}`));
    const btn = el('button', null, 'load full output');
    btn.addEventListener('click', async () => {
      btn.disabled = true;
      btn.textContent = 'loading…';
      try {
        const r = await fetch('api/overflow?path=' + encodeURIComponent(e.overflow.path));
        const text = await r.text();
        const pre = el('pre', 'body');
        setBody(pre, text);
        note.after(pre);
        btn.remove();
      } catch (err) {
        btn.textContent = 'failed: ' + err;
      }
    });
    note.appendChild(btn);
    wrap.appendChild(note);
  }

  if (open && e.body) {
    const pre = el('pre', 'body');
    setBody(pre, e.body);
    wrap.appendChild(pre);
  }
  return wrap;
}

const TAGS = {
  tool_use: '⚙',
  tool_result: '⮑',
  reasoning: '✻',
  user: '›',
  text: '·',
  status: '◆',
  notice: '!',
};
const tag = (e) => (e.tool ? TAGS[e.kind] + ' ' : TAGS[e.kind] || '·');

function renderAll() {
  renderBar();
  for (let i = 0; i < PANE_COUNT; i++) renderPane(i);
}

// ------------------------------------------------------------------ stream

function connect() {
  const conn = document.getElementById('conn');
  const es = new EventSource('api/stream');

  es.onopen = () => {
    conn.textContent = 'live';
    conn.className = 'pill ok';
  };
  es.onerror = () => {
    conn.textContent = 'reconnecting…';
    conn.className = 'pill bad';
  };
  es.onmessage = (msg) => {
    let f;
    try {
      f = JSON.parse(msg.data);
    } catch {
      return;
    }
    switch (f.type) {
      case 'snapshot':
        state.agents.clear();
        state.buffers.clear();
        panes.clear(); // buffers were replaced, not extended: rebuild from scratch
        (f.agents || []).forEach((a) => state.agents.set(a.id, a));
        Object.entries(f.buffers || {}).forEach(([id, evs]) => state.buffers.set(id, evs));
        state.slots = f.slots || [];
        state.pending = f.pending || [];
        renderAll();
        break;
      case 'agent': {
        // Any arrival at "live" is worth hearing: a brand-new agent, or one
        // that was settled and has picked its work back up — an hour can pass
        // before that happens, which is exactly when nobody is watching.
        // Snapshots never reach here, so loading the page with six agents
        // running stays silent, and backlog agents arrive done and are silent
        // for free.
        const prev = state.agents.get(f.agent.id);
        state.agents.set(f.agent.id, f.agent);
        if (f.agent.status === 'live' && !f.agent.backlog &&
            (!prev || prev.status !== 'live')) {
          maybeDing();
        }
        if (SESSION) renderAll(); // a new agent of this session may claim a pane
        else {
          renderBar();
          paintAgent(f.agent.id);
        }
        break;
      }
      case 'events': {
        const touched = new Set();
        for (const e of f.events || []) {
          if (!state.buffers.has(e.agentId)) state.buffers.set(e.agentId, []);
          state.buffers.get(e.agentId).push(e);
          touched.add(e.agentId);
        }
        touched.forEach(paintAgent);
        break;
      }
      case 'slots':
        state.slots = f.slots || [];
        state.pending = f.pending || [];
        renderAll();
        break;
    }
  };
}

// trimBuffer bounds one agent's client-side buffer. The hub caps what it holds
// in memory, but nothing capped what the browser accumulated, so a pane left
// open on a long-running agent grew until the tab died.
function trimBuffer(id) {
  const evs = state.buffers.get(id);
  if (!evs || evs.length <= MAX_EVENTS) return 0;
  const dropped = evs.length - MAX_EVENTS;
  evs.splice(0, dropped);
  return dropped;
}

function paintAgent(id) {
  const dropped = trimBuffer(id);
  const idx = slotIds().indexOf(id);
  if (idx < 0) return;

  // Dropping from the front of the buffer has to drop the same nodes from the
  // front of the pane, or the incremental append loses its place.
  const view = panes.get(idx);
  if (view && view.id === id && dropped) {
    for (let i = 0; i < dropped; i++) {
      const first = view.body.querySelector('.ev');
      if (!first) break;
      first.remove();
    }
    view.count = Math.max(0, view.count - dropped);
  }
  renderPane(idx);
}

// ----------------------------------------------------------------- history
// The search box queries the server, so it matches every indexed run rather
// than only the page currently rendered.

const PAGE = 50;
const history = { q: '', offset: 0, total: 0 };

async function loadHistory(append) {
  const list = document.getElementById('history-list');
  const count = document.getElementById('history-count');
  const more = document.getElementById('history-more');
  if (!append) {
    history.offset = 0;
    list.innerHTML = '';
  }

  const url = `api/history?limit=${PAGE}&offset=${history.offset}&q=${encodeURIComponent(history.q)}`;
  const data = await (await fetch(url)).json();
  history.total = data.total;

  for (const r of data.records || []) list.appendChild(historyRow(r));
  history.offset += (data.records || []).length;

  const shown = list.children.length;
  count.textContent = history.q
    ? `${history.total} match${history.total === 1 ? '' : 'es'} · showing ${shown}`
    : `${history.total} run${history.total === 1 ? '' : 's'} · showing ${shown}`;
  more.classList.toggle('hidden', shown >= history.total);
  more.textContent = `view more (${history.total - shown} left)`;
}

function historyRow(r) {
  const li = el('li', 'st-' + (r.status || 'done'));
  li.appendChild(el('div', null, `${r.provider} · ${r.name || r.id}`));
  const sub = [new Date(r.started).toLocaleString(), r.model];
  const nest = nesting(r);
  if (nest) sub.push(nest);
  if (r.title) sub.push('"' + r.title + '"');
  li.appendChild(el('div', 'muted', sub.filter(Boolean).join(' · ')));
  if (r.prompt) li.appendChild(el('div', 'muted', clip(r.prompt, 110)));

  li.addEventListener('click', async () => {
    document.querySelectorAll('#history-list li.sel').forEach((n) => n.classList.remove('sel'));
    li.classList.add('sel');
    const replay = document.getElementById('replay');
    replay.innerHTML = '<div class="muted">replaying…</div>';
    const res = await fetch('api/replay?id=' + encodeURIComponent(r.id));
    if (!res.ok) {
      replay.innerHTML = '<div class="muted">replay failed: ' + (await res.text()) + '</div>';
      return;
    }
    const data = await res.json();
    replay.innerHTML = '';
    replay.appendChild(el('div', 'muted', data.agent.source));
    for (const e of data.events || []) replay.appendChild(renderEvent(e));
  });
  return li;
}

const clip = (s, n) => (s.length > n ? s.slice(0, n) + '…' : s).replace(/\s+/g, ' ');

function openHistory() {
  document.getElementById('drawer').classList.remove('hidden');
  document.getElementById('replay').innerHTML = '<div class="muted">select a run to replay</div>';
  const box = document.getElementById('history-search');
  loadHistory(false).then(() => box.focus());
}

let searchTimer;
document.getElementById('history-search').addEventListener('input', (e) => {
  history.q = e.target.value.trim();
  clearTimeout(searchTimer);
  searchTimer = setTimeout(() => loadHistory(false), 120);
});
document.getElementById('history-more').addEventListener('click', () => loadHistory(true));

// -------------------------------------------------------------------- init

document.getElementById('btn-history').addEventListener('click', openHistory);
document.getElementById('btn-close').addEventListener('click', () =>
  document.getElementById('drawer').classList.add('hidden'));
document.getElementById('btn-reset').addEventListener('click', () => {
  layout = Object.assign({}, DEFAULT_LAYOUT);
  applyLayout(layout);
  localStorage.setItem(LAYOUT_KEY, JSON.stringify(layout));
});

initGutters();
initNotify();
renderAll();
connect();
// Elapsed times live in each pane's head, so the tick has to redraw those too;
// the bodies are left alone.
setInterval(() => {
  renderBar();
  for (const [slot, view] of panes) {
    fillHead(view.head, view.id ? state.agents.get(view.id) : null, slot);
  }
}, 1000);
