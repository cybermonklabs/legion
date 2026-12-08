import { expect, test } from "bun:test";

import {
  createKeymap,
  DIALOG_SCOPE,
  type KeyBinding,
  type Keymap,
} from "@legion/design/shell/keymap";

interface Harness {
  advance: (ms: number) => void;
  keymap: Keymap;
  /** Dispatches a keydown on `target` (default: body) and reports whether a binding claimed it. */
  press: (key: string, init?: KeyboardEventInit & { target?: Element }) => boolean;
}

function harness(isMac = false): Harness {
  const timers: { at: number; callback: () => void; handle: number }[] = [];
  let now = 0;
  let nextHandle = 1;
  const keymap = createKeymap({
    clearTimeout: (handle) => {
      const index = timers.findIndex((timer) => timer.handle === handle);
      if (index !== -1) timers.splice(index, 1);
    },
    isMac,
    setTimeout: (callback, ms) => {
      const handle = nextHandle++;
      timers.push({ at: now + ms, callback, handle });
      return handle;
    },
    strict: true,
  });
  return {
    advance: (ms) => {
      now += ms;
      const due = timers.filter((timer) => timer.at <= now);
      for (const timer of due) {
        timers.splice(timers.indexOf(timer), 1);
        timer.callback();
      }
    },
    keymap,
    press: (key, { target = document.body, ...init } = {}) => {
      const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...init });
      target.dispatchEvent(event);
      keymap.handleKeyDown(event);
      return event.defaultPrevented;
    },
  };
}

function binding(id: string, keys: KeyBinding["keys"], extra: Partial<KeyBinding> = {}) {
  let fired = 0;
  const definition: KeyBinding = {
    effect: "moves nothing",
    id,
    keys,
    label: id,
    run: () => (fired += 1),
    ...extra,
  };
  return { definition, fired: () => fired };
}

test("registering a strict prefix of an existing sequence throws in strict mode", () => {
  const { keymap } = harness();
  keymap.register("global", [binding("go-inbox", "g i").definition]);

  expect(() => keymap.register("inbox", [binding("g", "g").definition])).toThrow(/prefix/);
  expect(() => keymap.register("global", [binding("search", "$mod+k").definition])).not.toThrow();
  expect(() => keymap.register("global", [binding("mod-k-x", "Control+k x").definition])).toThrow(
    /prefix/
  );
});

test("an open dialog masks every scope beneath it and its own bindings still fire", () => {
  const { keymap, press } = harness();
  const inbox = binding("go-inbox", "g i");
  const next = binding("next", "j");
  const close = binding("close", "Escape");
  keymap.register("global", [inbox.definition]);
  const popInbox = keymap.pushScope("inbox");
  keymap.register("inbox", [next.definition]);
  keymap.register(DIALOG_SCOPE, [close.definition]);

  const popDialog = keymap.pushScope(DIALOG_SCOPE);
  expect(press("g")).toBe(false);
  expect(press("j")).toBe(false);
  expect(press("Escape")).toBe(true);
  expect(close.fired()).toBe(1);

  popDialog();
  press("g");
  press("i");
  press("j");
  expect(inbox.fired()).toBe(1);
  expect(next.fired()).toBe(1);
  popInbox();
  expect(press("j")).toBe(false);
});

test("a page scope mounted while a dialog is open still cannot fire beneath it", () => {
  const { keymap, press } = harness();
  const next = binding("next", "j");
  const close = binding("close", "Escape");
  keymap.register(DIALOG_SCOPE, [close.definition]);
  keymap.register("inbox", [next.definition]);

  // `?` on /agents, then browser Back to `/`: the Inbox pushes its scope above the open dialog.
  const popDialog = keymap.pushScope(DIALOG_SCOPE);
  keymap.pushScope("inbox");
  expect(press("j")).toBe(false);
  expect(next.fired()).toBe(0);
  expect(press("Escape")).toBe(true);
  expect(close.fired()).toBe(1);

  popDialog();
  expect(press("j")).toBe(true);
  expect(next.fired()).toBe(1);
});

test("the innermost scope wins, and a binding whose when() is false lets lower scopes fire", () => {
  const { keymap, press } = harness();
  const globalOpen = binding("open-global", "o");
  const inboxOpen = binding("open-inbox", "o", { when: () => false });
  keymap.register("global", [globalOpen.definition]);
  keymap.pushScope("inbox");
  keymap.register("inbox", [inboxOpen.definition]);

  press("o");
  expect(inboxOpen.fired()).toBe(0);
  expect(globalOpen.fired()).toBe(1);
  expect(keymap.describe().map((entry) => [entry.id, entry.enabled])).toEqual([
    ["open-global", true],
    ["open-inbox", false],
  ]);
});

test("project and board are page scopes: their bindings are described under their own scope and the innermost wins", () => {
  const { keymap, press } = harness();
  const toggleView = binding("toggle-view", "v");
  const nextCard = binding("next", "j");
  keymap.register("project", [toggleView.definition]);
  keymap.register("board", [nextCard.definition]);
  keymap.pushScope("project");
  keymap.pushScope("board");

  expect(keymap.describe().map((entry) => [entry.scope, entry.id])).toEqual([
    ["project", "toggle-view"],
    ["board", "next"],
  ]);
  expect(press("v")).toBe(true);
  expect(toggleView.fired()).toBe(1);
  expect(press("j")).toBe(true);
  expect(nextCard.fired()).toBe(1);
});

test("a binding two mounted instances register is described once, enabled when either applies", () => {
  const { keymap, press } = harness();
  let focused: "spec" | "runbook" | undefined;
  const spec = binding("comment-on-selection", "$mod+Alt+m", {
    inEditable: true,
    when: () => focused === "spec",
  });
  const runbook = binding("comment-on-selection", "$mod+Alt+m", {
    inEditable: true,
    when: () => focused === "runbook",
  });
  keymap.register("document", [spec.definition]);
  keymap.register("document", [runbook.definition]);
  keymap.pushScope("document");
  keymap.pushScope("document");

  const described = () =>
    keymap.describe().map((entry) => [entry.scope, entry.id, entry.enabled] as const);
  expect(described()).toEqual([["document", "comment-on-selection", false]]);
  focused = "runbook";
  expect(described()).toEqual([["document", "comment-on-selection", true]]);
  expect(press("m", { altKey: true, code: "KeyM", ctrlKey: true })).toBe(true);
  expect([spec.fired(), runbook.fired()]).toEqual([0, 1]);
});

test("actions() lists each scope below the innermost dialog once, innermost scope first", () => {
  const { keymap } = harness();
  const create = binding("create", "c");
  const toggleView = binding("toggle-view", "v");
  const closePalette = binding("close-palette", "Escape", { inEditable: true });
  keymap.register("global", [create.definition]);
  keymap.register("project", [toggleView.definition]);
  keymap.register(DIALOG_SCOPE, [closePalette.definition]);
  // A page can push its scope twice (a panel kept mounted while hidden); one row all the same.
  keymap.pushScope("project");
  keymap.pushScope("project");
  keymap.pushScope(DIALOG_SCOPE);

  expect(keymap.actions().map((action) => [action.scope, action.id])).toEqual([
    ["project", "toggle-view"],
    ["global", "create"],
  ]);
});

test("actions() orders a scope's rows by label, never by when its component registered them", () => {
  const { keymap } = harness();
  // Registration order is mount timing: the same page reached by a navigation and by a reload
  // registers its scopes in a different order, and the highlighted first row must not follow it.
  keymap.register("issue", [binding("set-p1", [], { label: "Set priority P1" }).definition]);
  keymap.register("global", [binding("go-inbox", "g i", { label: "Go to Inbox" }).definition]);
  keymap.register("issue", [binding("close", [], { label: "Close issue" }).definition]);
  keymap.register("global", [binding("create", "c", { label: "Create issue" }).definition]);
  keymap.pushScope("issue");

  expect(keymap.actions().map((action) => action.label)).toEqual([
    "Close issue",
    "Set priority P1",
    "Create issue",
    "Go to Inbox",
  ]);
});

test("actions() omits palette:false, multi-key, inEditable and unavailable bindings", () => {
  const { keymap } = harness();
  const next = binding("next", "j", { palette: false });
  const arrows = binding("arrows", ["ArrowDown", "ArrowUp"]);
  const search = binding("search", "$mod+k", { inEditable: true });
  const move = binding("move", "Shift+J", { when: () => false });
  const open = binding("open", "o");
  keymap.register("board", [
    next.definition,
    arrows.definition,
    search.definition,
    move.definition,
    open.definition,
  ]);
  keymap.pushScope("board");

  expect(keymap.actions().map((action) => action.id)).toEqual(["open"]);
});

test("an inEditable binding is no row unless it says palette: true, which makes it one", () => {
  const { keymap } = harness();
  const back = binding("back", "Escape", { inEditable: true });
  const send = binding("send", "$mod+Enter", { inEditable: true, palette: true });
  keymap.register("board", [back.definition, send.definition]);
  keymap.pushScope("board");

  expect(keymap.actions().map((action) => action.id)).toEqual(["send"]);
});

test("a binding with several keys is a row only when it says so, and the row presses its first key", () => {
  const { keymap } = harness();
  let pressed = "";
  const ascend = binding("ascend", ["h", "ArrowLeft"], {
    label: "Up one level",
    palette: true,
    run: (event) => {
      pressed = event.key;
    },
  });
  const arrows = binding("arrows", ["ArrowDown", "ArrowUp"]);
  keymap.register("architecture", [ascend.definition, arrows.definition]);
  keymap.pushScope("architecture");

  const rows = keymap.actions();
  expect(rows.map((action) => action.id)).toEqual(["ascend"]);
  rows[0]?.run();
  expect(pressed).toBe("h");
});

test("a keyless binding never fires on a key press yet is offered as an action", () => {
  const { keymap, press } = harness();
  const close = binding("close", [], { label: "Close issue" });
  keymap.register("issue", [close.definition]);
  keymap.pushScope("issue");

  expect(press("c")).toBe(false);
  expect(press("Enter")).toBe(false);
  expect(close.fired()).toBe(0);
  expect(keymap.describe().map((entry) => [entry.id, entry.keys])).toEqual([["close", []]]);
  expect(keymap.actions()).toMatchObject([
    { id: "close", keys: [], label: "Close issue", scope: "issue" },
  ]);
});

test("a row runs its binding only if the binding still applies when the row is chosen", () => {
  const { keymap } = harness();
  let closed = true;
  const reopen = binding("reopen", [], { label: "Reopen issue", when: () => closed });
  keymap.register("issue", [reopen.definition]);
  keymap.pushScope("issue");
  const [row] = keymap.actions();

  // The issue was reopened elsewhere while the palette was open: the row's control has gone.
  closed = false;
  row?.run();
  expect(reopen.fired()).toBe(0);

  closed = true;
  row?.run();
  expect(reopen.fired()).toBe(1);
});

test("a row does nothing once its binding's component has unregistered it", () => {
  const { keymap } = harness();
  const close = binding("close", [], { label: "Close issue" });
  const unregister = keymap.register("issue", [close.definition]);
  keymap.pushScope("issue");
  const [row] = keymap.actions();

  // The issue header unmounted while the palette was open (the page fell to its error view).
  unregister();
  row?.run();
  expect(close.fired()).toBe(0);
});
