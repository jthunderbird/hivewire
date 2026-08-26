// A DOM small enough to read and large enough to run ../assets/app.js, so the
// pane renderer can be exercised without a browser. Nodes carry a serial number
// because the property that matters most here is *identity*: a pane that is
// updated in place keeps its event nodes, and one that is rebuilt does not.
//
// Run by render_js_test.go via `node`.
'use strict';
const fs = require('fs');
const path = require('path');

let NODE_SERIAL = 0;

class ClassList {
  constructor(node) { this.node = node; }
  get _set() { return new Set((this.node.className || '').split(/\s+/).filter(Boolean)); }
  _write(s) { this.node.className = [...s].join(' '); }
  add(c) { const s = this._set; s.add(c); this._write(s); }
  remove(c) { const s = this._set; s.delete(c); this._write(s); }
  contains(c) { return this._set.has(c); }
  toggle(c, on) { on ? this.add(c) : this.remove(c); }
}

class El {
  constructor(tag) {
    this.tagName = (tag || 'div').toUpperCase();
    this.serial = ++NODE_SERIAL;      // identity, for "was this node reused?"
    this.children = [];
    this.parentNode = null;
    this.className = '';
    this.id = '';
    this.dataset = {};
    this._text = '';
    this.listeners = {};
    this.attrs = {};
    this.style = { setProperty() {} };
    this.scrollTop = 0; this.scrollHeight = 0; this.clientHeight = 0;
  }
  get firstChild() { return this.children[0] || null; }
  get textContent() {
    return this.children.length ? this.children.map((c) => c.textContent).join('') : this._text;
  }
  set textContent(v) { this._text = String(v); this.children = []; }
  set innerHTML(v) {
    if (v === '') { this.children.forEach((c) => (c.parentNode = null)); this.children = []; this._text = ''; }
    else this._text = String(v);
  }
  get innerHTML() { return this._text; }
  get classList() { return new ClassList(this); }
  appendChild(c) { c.parentNode = this; this.children.push(c); this.scrollHeight += 20; return c; }
  remove() {
    if (!this.parentNode) return;
    const i = this.parentNode.children.indexOf(this);
    if (i >= 0) this.parentNode.children.splice(i, 1);
    this.parentNode = null;
  }
  replaceWith(next) {
    if (!this.parentNode) return;
    const i = this.parentNode.children.indexOf(this);
    if (i >= 0) { this.parentNode.children[i] = next; next.parentNode = this.parentNode; }
    this.parentNode = null;
  }
  after(next) {
    if (!this.parentNode) return;
    const i = this.parentNode.children.indexOf(this);
    this.parentNode.children.splice(i + 1, 0, next);
    next.parentNode = this.parentNode;
  }
  addEventListener(ev, fn) { (this.listeners[ev] ||= []).push(fn); }
  // Attributes are only ever set, never read back, so recording them is enough.
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return this.attrs[k]; }
  click() { for (const fn of this.listeners.click || []) fn({}); }
  removeEventListener() {}
  setPointerCapture() {}
  getBoundingClientRect() { return { left: 0, top: 0, width: 100, height: 100 }; }
  focus() {}
  matches(sel) {
    if (sel.startsWith('.')) {
      const [, cls, attr, val] = sel.match(/^\.([\w-]+)(?:\[([\w-]+)="([^"]*)"\])?$/) || [];
      if (!cls) return false;
      if (!new ClassList(this).contains(cls)) return false;
      if (attr) return String(this.dataset[attr.replace(/^data-/, '')]) === val;
      return true;
    }
    if (sel.startsWith('#')) return this.id === sel.slice(1);
    return this.tagName === sel.toUpperCase();
  }
  _walk(out) { for (const c of this.children) { out.push(c); c._walk(out); } return out; }
  querySelectorAll(sel) {
    // "#parent tag" — the only descendant selector the page uses.
    const parts = sel.split(/\s+/).filter(Boolean);
    if (parts.length === 2) {
      const scope = this.querySelector(parts[0]);
      return scope ? scope._walk([]).filter((n) => n.matches(parts[1])) : [];
    }
    return this._walk([]).filter((n) => n.matches(sel));
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}

function build() {
  const root = new El('body');
  const byId = {};
  const mk = (tag, id, cls, parent) => {
    const n = new El(tag);
    if (id) { n.id = id; byId[id] = n; }
    if (cls) n.className = cls;
    (parent || root).appendChild(n);
    return n;
  };
  ['brand', 'conn', 'counts', 'pending', 'btn-history', 'btn-reset', 'btn-close',
   'history-search', 'history-count', 'history-list', 'history-more', 'replay',
   'drawer'].forEach((id) => mk('div', id));
  const grid = mk('div', 'grid');
  const left = mk('div', 'col-left', 'col', grid);
  const right = mk('div', 'col-right', 'col', grid);
  [0, 1].forEach((i) => { const p = mk('section', '', 'pane', left); p.dataset.slot = String(i); });
  [2, 3].forEach((i) => { const p = mk('section', '', 'pane', right); p.dataset.slot = String(i); });

  // The notify control, matching index.html: three fused buttons, one active.
  const seg = mk('span', 'notify', 'seg');
  for (const mode of ['off', 'hidden', 'unfocused']) {
    const b = mk('button', '', '', seg);
    b.dataset.mode = mode;
    b.textContent = mode;
  }
  return { root, byId };
}

const { root, byId } = build();
// titleWrites counts assignments rather than distinct values, so a test can
// prove the renderer does not repaint the tab strip when nothing changed.
let titleValue = 'hivewire'; // the real one starts from index.html's <title>
let titleWrites = 0;

// Where the viewer is. The real values come from the browser; here they are
// set directly so the "should this make a sound?" decision can be tested.
const viewer = { hidden: false, focused: true };

// dings records every note actually played, so the checks can assert on sound
// without any audio hardware.
const dings = [];

const cssVars = [];

const document = {
  get title() { return titleValue; },
  set title(v) { titleValue = String(v); titleWrites++; },
  get hidden() { return viewer.hidden; },
  hasFocus: () => viewer.focused,
  addEventListener() {},
  documentElement: { style: { setProperty: (k, v) => { cssVars.push([k, v]); } } },
  getElementById: (id) => byId[id] || null,
  createElement: (t) => new El(t),
  createTextNode: (s) => { const n = new El('#text'); n.textContent = String(s); return n; },
  querySelector: (s) => root.querySelector(s),
  querySelectorAll: (s) => root.querySelectorAll(s),
};

let sse = null;
class EventSource { constructor() { sse = this; } }

// The ding cooldown is measured against Date.now(). A whole test file runs well
// inside one cooldown window, so the page is given a clock the checks can move.
const stored = [];
let clockSkew = 0;
class FakeDate extends Date {
  static now() { return Date.now() + clockSkew; }
}

// A WebAudio stand-in. It records the oscillator that gets started rather than
// producing sound: what is testable here is whether a ding was decided on and
// with which voice, not whether a speaker moved.
class FakeParam {
  constructor(osc, name) { this.osc = osc; this.name = name; }
  setValueAtTime(v) { this.osc[this.name] = v; }
  exponentialRampToValueAtTime(v) { this.osc[this.name + 'To'] = v; }
}
class FakeNode {
  constructor(kind) { this.kind = kind; this.gain = new FakeParam(this, 'gainValue'); }
  connect(n) { return n; }
  start() {
    // ding() starts two oscillators: the carrier, whose pitch is scheduled with
    // setValueAtTime, and the vibrato LFO, whose frequency is assigned outright.
    // Only the carrier is the sound.
    // FakeParam writes through to the node, so the scheduled pitch lands on the
    // oscillator itself; the LFO never gets one because its frequency is
    // assigned outright rather than scheduled.
    if (this.kind === 'osc' && this.value0 !== undefined) {
      dings.push({ type: this.type, f0: this.value0, f1: this.value0To });
    }
  }
  stop() {}
}
class FakeOsc extends FakeNode {
  constructor() {
    super('osc');
    this.frequency = new FakeParam(this, 'value0');
  }
}
class AudioContext {
  constructor() { this.state = 'running'; this.currentTime = 0; this.destination = new FakeNode('dest'); }
  resume() { this.state = 'running'; return Promise.resolve(); }
  createOscillator() { return new FakeOsc(); }
  createGain() { return new FakeNode('gain'); }
}

const globals = {
  document, EventSource, AudioContext, Date: FakeDate, window: { AudioContext },
  localStorage: {
    getItem: () => null,
    // Recorded rather than discarded: zoom must never write the layout back.
    setItem: (k, v) => { stored.push([k, v]); },
  },
  setInterval: () => 0, clearTimeout: () => {}, setTimeout: () => 0,
  // /api/config is the only fetch the page makes at startup; rejecting it makes
  // the notify default fall back to off, which each test then sets explicitly.
  fetch: () => Promise.reject(new Error('no network in the harness')),
  console,
};

const src = fs.readFileSync(path.join(__dirname, '..', 'assets', 'app.js'), 'utf8');
const names = Object.keys(globals);
// app.js is a plain script, so it is evaluated with the globals it expects
// injected as parameters, and its internals handed back for assertions.
const fn = new Function(...names, src + '\n;return {state, panes, PANE_COUNT, MAX_EVENTS, renderPane, tabTitle, setNotifyMode, DING_COOLDOWN_MS, toggleZoom};');
const app = fn(...names.map((n) => globals[n]));

module.exports = {
  app, document, root, viewer, dings,
  titleWrites: () => titleWrites,
  stored, cssVars,
  advanceClock: (ms) => { clockSkew += ms; },
  send: (frame) => sse.onmessage({ data: JSON.stringify(frame) }) };
