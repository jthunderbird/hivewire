// Checks that the web UI updates panes in place, folds oversized bodies, and
// bounds its own buffers. Run by render_js_test.go via `node`.
'use strict';
const { app, document, send, titleWrites, viewer, dings, advanceClock, stored, cssVars } = require('./dom');

let failures = 0;
const check = (name, cond, detail) => {
  console.log(`  ${cond ? 'PASS' : 'FAIL'}  ${name}${detail ? '  — ' + detail : ''}`);
  if (!cond) failures++;
};

const pane0 = () => document.querySelector('.pane[data-slot="0"]');
const body0 = () => pane0().querySelector('.pane-body');
const evNodes = () => body0().querySelectorAll('.ev');

const agent = (over) => Object.assign({
  id: 'omp:a1', nativeId: 'a1', provider: 'omp', model: 'claude-opus-5',
  name: 'scout', title: 'audit', status: 'live', depth: 1,
  started: new Date(Date.now() - 5000).toISOString(),
  updated: new Date().toISOString(), tokens: { total: 0 }, toolCount: 0,
}, over);

let seq = 0;
const event = (over) => Object.assign({
  seq: ++seq, agentId: 'omp:a1', ts: new Date().toISOString(),
  kind: 'text', header: 'line ' + seq, body: 'line ' + seq, lines: 1,
}, over);

send({ type: 'snapshot', agents: [agent()], slots: ['omp:a1', '', '', ''], pending: [], buffers: {} });

console.log('\n== incremental rendering ==');
send({ type: 'events', events: [event(), event(), event()] });
const first3 = evNodes().map((n) => n.serial);
check('three events rendered', evNodes().length === 3, `${evNodes().length} nodes`);

send({ type: 'events', events: [event()] });
const after4 = evNodes().map((n) => n.serial);
check('fourth event appended', after4.length === 4);
check('existing event nodes reused, not rebuilt',
  JSON.stringify(after4.slice(0, 3)) === JSON.stringify(first3),
  `before=[${first3}] after=[${after4.slice(0, 3)}]`);

// The old renderer rebuilt every node on every frame; count node identities
// created across many frames to prove that is gone.
const before = after4[3];
for (let i = 0; i < 50; i++) send({ type: 'events', events: [event()] });
const nodes = evNodes();
check('50 more frames appended 50 nodes', nodes.length === 54, `${nodes.length} nodes`);
check('the node from frame 4 is still the same object', nodes[3].serial === before);

console.log('\n== head refresh does not disturb the body ==');
const bodyBefore = evNodes().map((n) => n.serial);
send({ type: 'agent', agent: agent({ status: 'done', toolCount: 7 }) });
check('status change kept every event node',
  JSON.stringify(evNodes().map((n) => n.serial)) === JSON.stringify(bodyBefore));
check('head reflects the new status',
  pane0().querySelector('.status-chip').textContent === 'DONE',
  pane0().querySelector('.status-chip').textContent);
check('pane class follows status', pane0().className.includes('done'), pane0().className);

console.log('\n== byte-based folding ==');
send({ type: 'agent', agent: agent({ status: 'live' }) });
const big = 'x'.repeat(200000); // one line, 200 KB — lines === 1
send({ type: 'events', events: [event({ kind: 'tool_result', header: 'huge', body: big, lines: 1 })] });
const last = evNodes()[evNodes().length - 1];
check('single-line 200 KB body is folded, not pasted in',
  last.querySelector('.chev') !== null && last.querySelector('pre') === null);
check('header carries a size hint',
  (last.querySelector('.lines') || {}).textContent === '  (195.3 KB)',
  (last.querySelector('.lines') || {}).textContent);

const small = 'a\nb\nc';
send({ type: 'events', events: [event({ kind: 'text', header: 'small', body: small, lines: 3 })] });
const tail = evNodes()[evNodes().length - 1];
check('a short body still renders open', tail.querySelector('pre') !== null);

console.log('\n== client buffer cap ==');
const cap = app.MAX_EVENTS;
const batch = [];
for (let i = 0; i < cap + 300; i++) batch.push(event());
send({ type: 'events', events: batch });
check(`buffer capped at ${cap}`, app.state.buffers.get('omp:a1').length === cap,
  String(app.state.buffers.get('omp:a1').length));
check('DOM node count matches the buffer', evNodes().length === cap, String(evNodes().length));
check('oldest events dropped from the front, newest kept',
  app.state.buffers.get('omp:a1').slice(-1)[0].seq === seq);

console.log('\n== live count in the tab title ==');
// The count is whatever renderBar already computes, so drive it the way the
// stream does rather than calling the formatter directly.
const setAgents = (...agents) => send({
  type: 'snapshot', agents, slots: [agents.length ? agents[0].id : '', '', '', ''],
  pending: [], buffers: {},
});

setAgents();
check('no agents leaves the title alone', document.title === 'hivewire', document.title);

setAgents(agent({ id: 'omp:a1', status: 'live' }));
check('one live agent reads singular', document.title === 'hivewire (1 agent)', document.title);

setAgents(
  agent({ id: 'omp:a1', status: 'live' }),
  agent({ id: 'omp:a2', status: 'live' }),
  agent({ id: 'omp:a3', status: 'live' }),
);
check('three live agents read plural', document.title === 'hivewire (3 agents)', document.title);

setAgents(
  agent({ id: 'omp:a1', status: 'live' }),
  agent({ id: 'omp:a2', status: 'done' }),
  agent({ id: 'omp:a3', status: 'error' }),
  agent({ id: 'omp:a4', status: 'done', backlog: true }),
);
check('only live agents are counted', document.title === 'hivewire (1 agent)', document.title);

setAgents(agent({ id: 'omp:a1', status: 'done' }));
check('title returns to plain hivewire when the last agent finishes',
  document.title === 'hivewire', document.title);

// Agents waiting for a pane are still running, and the header's own pill counts
// them, so the tab must agree with it.
const many = [];
for (let i = 0; i < 6; i++) many.push(agent({ id: 'omp:w' + i, status: 'live' }));
setAgents(...many);
check('agents waiting for a slot still count',
  document.title === 'hivewire (6 agents)', document.title);
check('tab and header pill agree',
  document.getElementById('counts').textContent === '6 live · 6 seen',
  document.getElementById('counts').textContent);

// renderBar runs once a second to keep elapsed times honest. Rewriting the
// title on every one of those would repaint the tab strip for nothing.
setAgents(agent({ id: 'omp:a1', status: 'live' }));
const writesBefore = titleWrites();
for (let i = 0; i < 20; i++) send({ type: 'agent', agent: agent({ id: 'omp:a1', status: 'live' }) });
check('an unchanged count does not rewrite the title',
  titleWrites() === writesBefore, `${titleWrites() - writesBefore} redundant writes`);
check('…but a real change still lands', (() => {
  send({ type: 'agent', agent: agent({ id: 'omp:a1', status: 'done' }) });
  return document.title === 'hivewire' && titleWrites() === writesBefore + 1;
})(), document.title);

console.log('\n== notification sound ==');

// Each case starts from a known viewer position, a chosen mode, and an empty
// ding log; the cooldown is defeated by rewinding it between cases.
function notifyCase({ mode, hidden, focused }) {
  dings.length = 0;
  viewer.hidden = hidden;
  viewer.focused = focused;
  app.setNotifyMode(mode, false);
  // Every case would otherwise land inside the previous one's cooldown.
  advanceClock(app.DING_COOLDOWN_MS * 2);
  send({ type: 'snapshot', agents: [], slots: ['', '', '', ''], pending: [], buffers: {} });
}

// arrive delivers an agent frame, which is the only path that can make a sound.
let uid = 0;
const arrive = (over) => send({
  type: 'agent',
  agent: agent(Object.assign({ id: 'omp:n' + ++uid, status: 'live' }, over)),
});

notifyCase({ mode: 'off', hidden: true, focused: false });
arrive();
check('mode off never sounds', dings.length === 0, `${dings.length} dings`);

notifyCase({ mode: 'hidden', hidden: false, focused: true });
arrive();
check('watching the tab stays silent', dings.length === 0, `${dings.length} dings`);

// The case the "hidden" default exists for: hivewire visible on a second
// monitor while the viewer types elsewhere. Nothing should sound.
notifyCase({ mode: 'hidden', hidden: false, focused: false });
arrive();
check('visible but unfocused stays silent in hidden mode',
  dings.length === 0, `${dings.length} dings`);

notifyCase({ mode: 'unfocused', hidden: false, focused: false });
arrive();
check('…but does sound in unfocused mode', dings.length === 1, `${dings.length} dings`);

notifyCase({ mode: 'hidden', hidden: true, focused: false });
arrive();
check('a backgrounded tab sounds', dings.length === 1, `${dings.length} dings`);
check('and it is the buzz-rise voice',
  dings[0] && dings[0].type === 'sawtooth' && dings[0].f0 === 150 && dings[0].f1 === 260,
  JSON.stringify(dings[0]));

// A new agent and a resumption are both arrivals at "live" and both matter —
// an hour can pass before a settled agent picks its work back up.
notifyCase({ mode: 'hidden', hidden: true, focused: false });
send({ type: 'agent', agent: agent({ id: 'omp:r1', status: 'live' }) });
check('a brand-new agent sounds', dings.length === 1, `${dings.length} dings`);

dings.length = 0;
send({ type: 'agent', agent: agent({ id: 'omp:r1', status: 'live', toolCount: 3 }) });
check('an agent that was already live does not sound again',
  dings.length === 0, `${dings.length} dings`);

send({ type: 'agent', agent: agent({ id: 'omp:r1', status: 'done' }) });
check('finishing does not sound', dings.length === 0, `${dings.length} dings`);

// Move past the cooldown so the resumption is judged on its own merits.
advanceClock(app.DING_COOLDOWN_MS * 2);
send({ type: 'agent', agent: agent({ id: 'omp:r1', status: 'live' }) });
check('resuming after settling sounds',
  dings.length === 1, `${dings.length} dings — a settled agent picking back up is the point`);

// Backlog agents arrive already done, so they are silent without special care.
notifyCase({ mode: 'hidden', hidden: true, focused: false });
send({ type: 'agent', agent: agent({ id: 'omp:b1', status: 'done', backlog: true }) });
check('backlog agents are silent', dings.length === 0, `${dings.length} dings`);

// Loading the page while several agents run must not produce a burst.
notifyCase({ mode: 'hidden', hidden: true, focused: false });
send({
  type: 'snapshot',
  agents: [agent({ id: 'omp:s1', status: 'live' }), agent({ id: 'omp:s2', status: 'live' })],
  slots: ['omp:s1', 'omp:s2', '', ''], pending: [], buffers: {},
});
check('a snapshot full of running agents is silent', dings.length === 0, `${dings.length} dings`);

// Several agents spawning together must not stack into one muddy noise.
notifyCase({ mode: 'hidden', hidden: true, focused: false });
arrive(); arrive(); arrive();
check('bursts are collapsed by the cooldown', dings.length === 1, `${dings.length} dings`);

console.log('\n== notify control ==');
const segs = () => [...document.querySelectorAll('.seg button')];
app.setNotifyMode('unfocused', false);
check('the active segment is the only one highlighted',
  segs().filter((b) => b.className.includes('on')).length === 1 &&
  segs().find((b) => b.className.includes('on')).dataset.mode === 'unfocused',
  segs().map((b) => b.dataset.mode + (b.className.includes('on') ? '*' : '')).join(' '));

app.setNotifyMode('nonsense', false);
check('an unknown mode falls back to off',
  segs().find((b) => b.className.includes('on')).dataset.mode === 'off',
  segs().map((b) => b.dataset.mode + (b.className.includes('on') ? '*' : '')).join(' '));

console.log('\n== zoom ==');

send({
  type: 'snapshot',
  agents: [agent({ id: 'omp:z1', status: 'live' }), agent({ id: 'omp:z2', status: 'done' })],
  slots: ['omp:z1', 'omp:z2', '', ''], pending: [], buffers: {},
});

const grid = () => document.getElementById('grid');
const pane = (i) => document.querySelector(`.pane[data-slot="${i}"]`);
const zoomBtn = (i) => pane(i).querySelector('.pane-zoom');

check('every pane has a zoom button, idle ones included',
  document.querySelectorAll('.pane-zoom').length === 4,
  String(document.querySelectorAll('.pane-zoom').length));
check('it starts as the expand symbol',
  zoomBtn(0).textContent === '⤢', zoomBtn(0).textContent);

// The layout is the thing retract must not disturb, so snapshot what has been
// written to it before touching zoom at all.
const layoutWrites = stored.filter((kv) => kv[0] === 'hivewire.layout').length;
const varWrites = cssVars.length;

zoomBtn(1).click();
check('clicking expands that pane', pane(1).className.includes('zoom'), pane(1).className);
check('the grid enters the zoomed state', grid().className.includes('zoomed'), grid().className);
check('its column is the one that fills', pane(1).parentNode.className.includes('zoom-col'),
  pane(1).parentNode.className);
check('the other column is not marked',
  !pane(2).parentNode.className.includes('zoom-col'), pane(2).parentNode.className);
check('the sibling sharing its column is not marked as the zoomed pane',
  !pane(0).className.includes('zoom'), pane(0).className);
check('the symbol becomes retract', zoomBtn(1).textContent === '⤡', zoomBtn(1).textContent);
check('the title tells you what it will do',
  zoomBtn(1).getAttribute('aria-label').includes('previous layout'),
  zoomBtn(1).getAttribute('aria-label'));

// A slot whose agent goes away while zoomed must keep its way out.
send({ type: 'slots', slots: ['omp:z1', '', '', ''], pending: [] });
check('an emptied zoomed pane still has a button to escape with',
  zoomBtn(1) !== null && zoomBtn(1).textContent === '⤡',
  zoomBtn(1) ? zoomBtn(1).textContent : 'gone');

zoomBtn(1).click();
check('clicking again retracts', !grid().className.includes('zoomed'), grid().className);
check('no pane is left marked',
  document.querySelectorAll('.pane').filter((p) => p.className.includes('zoom')).length === 0);
check('no column is left marked',
  document.querySelectorAll('.col').filter((c) => c.className.includes('zoom-col')).length === 0);

// The point of the whole design: zoom is a display state, so retracting comes
// back to the layout that was there rather than a reset one.
check('zoom never wrote the stored layout',
  stored.filter((kv) => kv[0] === 'hivewire.layout').length === layoutWrites,
  `${stored.filter((kv) => kv[0] === 'hivewire.layout').length - layoutWrites} writes`);
check('zoom never touched the column or row proportions',
  cssVars.length === varWrites, `${cssVars.length - varWrites} property writes`);

// Zooming a second pane while one is already zoomed swaps rather than stacks.
zoomBtn(0).click();
zoomBtn(0) && app.toggleZoom(2);
check('only one pane is ever zoomed',
  document.querySelectorAll('.pane').filter((p) => p.className.includes('zoom')).length === 1,
  String(document.querySelectorAll('.pane').filter((p) => p.className.includes('zoom')).length));
app.toggleZoom(2);

console.log('\n== pane count follows the markup ==');
check('PANE_COUNT is 4', app.PANE_COUNT === 4, String(app.PANE_COUNT));

console.log(`\n${failures === 0 ? 'ALL CHECKS PASSED' : failures + ' CHECK(S) FAILED'}`);
process.exit(failures === 0 ? 0 : 1);
