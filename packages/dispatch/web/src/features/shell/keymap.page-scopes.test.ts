import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { stripComments } from "@legion/design/checks/strip-comments";
import {
  appKeymap,
  createKeymap,
  DIALOG_SCOPE,
  type KeyBinding,
  type Keymap,
  useKeymap,
} from "@legion/design/shell/keymap";
import { renderHook } from "@testing-library/react";

import { askCardLeadKeys, registerAskCard, useAskCardKeys } from "../inbox/ask-card-keys";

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

test("conflicts names two bindings of one scope that one press fires while both apply", () => {
  const { keymap } = harness();
  let cardHeld = true;
  keymap.register("ask", [
    { effect: "moves nothing", id: "rewrite", keys: "r", label: "Rewrite", run: () => {} },
  ]);
  keymap.register("ask", [
    {
      effect: "moves nothing",
      id: "rewrite",
      keys: "r",
      label: "Rewrite",
      run: () => {},
      when: () => cardHeld,
    },
  ]);
  // Another scope's `r`, and a different key, are no conflict.
  keymap.register("issue", [
    { effect: "moves nothing", id: "refresh", keys: "r", label: "Refresh", run: () => {} },
  ]);
  keymap.register("ask", [
    { effect: "moves nothing", id: "ask-back", keys: "b", label: "Ask back", run: () => {} },
  ]);
  expect(keymap.conflicts()).toEqual([
    { first: "rewrite", keys: "r", scope: "ask", second: "rewrite" },
  ]);
  // A binding whose `when()` stands down is no conflict.
  cardHeld = false;
  expect(keymap.conflicts()).toEqual([]);
});

test("conflicts counts in a text field only the bindings that fire in one", () => {
  const { keymap } = harness();
  keymap.register("inbox", [
    { effect: "moves nothing", id: "clear", keys: "Escape", label: "Clear", run: () => {} },
  ]);
  keymap.register("inbox", [
    {
      effect: "moves nothing",
      id: "leave",
      inEditable: true,
      keys: "Escape",
      label: "Leave",
      run: () => {},
    },
  ]);
  expect(keymap.conflicts()).toEqual([
    { first: "clear", keys: "Escape", scope: "inbox", second: "leave" },
  ]);
  const field = document.body.appendChild(document.createElement("textarea"));
  try {
    field.focus();
    expect(keymap.conflicts()).toEqual([]);
  } finally {
    field.remove();
  }
});

/** The single keys an ask card binds (`ask-card-keys.ts`): its menu's letters, `w`, `1`–`9` and
 *  Enter. */
const CARD_KEYS = ["r", "b", "n", "a", "d", "w", "1", "2", "3", "4", "5", "6", "7", "8", "9"];

/** Presses `key` on the focused element, through the application's registry, as
 *  `KeymapProvider`'s listener does. */
function pressInApp(key: string): void {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key });
  (document.activeElement ?? document.body).dispatchEvent(event);
  appKeymap.handleKeyDown(event);
}

test("no two card bindings can act at once in any scope, and the card's scope takes its keys before the page's", () => {
  const ran: string[] = [];
  // Two open asks on one page, as a decision block and the margin draw one ask twice, each
  // offering every action a card has: one option and the answer box.
  const cards = ["first", "second"].map((name) => {
    const element = document.body.appendChild(document.createElement("div"));
    element.setAttribute("data-ask-answering", "");
    element.tabIndex = -1;
    const option = element.appendChild(document.createElement("input"));
    option.type = "radio";
    option.setAttribute("data-ask-option", "");
    option.addEventListener("click", () => ran.push(`${name} option`));
    const box = element.appendChild(document.createElement("textarea"));
    box.setAttribute("data-ask-answer", "");
    const act = (what: string) => () => {
      ran.push(`${name} ${what}`);
    };
    const release = registerAskCard(element, {
      askBack: act("ask back"),
      canDefine: () => true,
      decline: act("decline"),
      define: () => {
        ran.push(`${name} define`);
        return true;
      },
      handOn: act("hand on"),
      hasSelection: () => true,
      rewrite: act("rewrite"),
      send: act("send"),
      stopAskingBack: () => false,
      toggleOriginal: act("original"),
    });
    return { box, element, release };
  });
  // A card is in hand while it holds the focus. Each registers its keys in every scope a host
  // puts them in: the card's own, and the dialog's, which the Inbox's drawer is.
  const hooks = cards.flatMap(({ element }) => {
    const held = () => (element.contains(document.activeElement) ? element : null);
    return (["ask", DIALOG_SCOPE] as const).map((scope) =>
      renderHook(() => useAskCardKeys(held, askCardLeadKeys(held), scope))
    );
  });
  // The page under the cards binds the same keys in its own scope.
  const page = renderHook(() =>
    useKeymap(
      "issue",
      [...CARD_KEYS, "Enter"].map((key) => ({
        effect: "moves nothing" as const,
        id: `page-${key}`,
        keys: key,
        label: key,
        run: () => ran.push(`page ${key}`),
      }))
    )
  );
  const leaveIssue = appKeymap.pushScope("issue");
  const leaveAsk = appKeymap.pushScope("ask");
  const [first] = cards;
  if (first === undefined) throw new Error("no card was drawn");
  try {
    // With the focus on either card, and on none, one press reaches one binding of a scope.
    for (const focus of [first.element, cards[1]?.element, document.body]) {
      focus?.focus();
      expect(
        appKeymap.conflicts().filter((conflict) => [...CARD_KEYS, "Enter"].includes(conflict.keys))
      ).toEqual([]);
    }
    // The card holding the focus takes each key before the page, and the other card none.
    first.element.focus();
    for (const key of ["r", "b", "a", "n", "d", "w", "1"]) pressInApp(key);
    pressInApp("Enter");
    expect(ran).toEqual([
      "first rewrite",
      "first ask back",
      "first hand on",
      "first decline",
      "first define",
      "first original",
      "first option",
    ]);
    expect(document.activeElement).toBe(first.box);
    // With no card in hand, the page's keys act.
    first.box.blur();
    ran.length = 0;
    pressInApp("r");
    pressInApp("Enter");
    expect(ran).toEqual(["page r", "page Enter"]);
  } finally {
    leaveAsk();
    leaveIssue();
    page.unmount();
    for (const hook of hooks) hook.unmount();
    for (const { element, release } of cards) {
      release();
      element.remove();
    }
  }
});

/**
 * The browser and macOS keys Define's key avoids, as the four pages listed them: every shortcut
 * of each page that holds Ctrl and Alt, or Cmd with Option or Control, and a letter or a digit.
 * Each row cites its page; Firefox's live page served a bot challenge, so its copy on the
 * Internet Archive was read.
 */
const BROWSER_AND_MACOS_KEYS: readonly {
  readonly page: string;
  readonly keys: readonly string[];
}[] = [
  {
    page: "Chrome, https://support.google.com/chrome/answer/157179 (no Ctrl+Alt letter key on Windows or Linux)",
    keys: [
      "Cmd+Option+B",
      "Cmd+Option+F",
      "Cmd+Option+I",
      "Cmd+Option+J",
      "Cmd+Option+N",
      "Cmd+Option+P",
      "Cmd+Option+U",
      "Cmd+Option+Shift+A",
      "Cmd+Option+Shift+I",
    ],
  },
  {
    page: "Firefox, https://support.mozilla.org/en-US/kb/keyboard-shortcuts-perform-firefox-tasks-quickly (its Internet Archive copy)",
    keys: [
      "Ctrl+Alt+G",
      "Ctrl+Alt+P",
      "Ctrl+Alt+R",
      "Ctrl+Alt+Z",
      "Cmd+Option+G",
      "Cmd+Option+P",
      "Cmd+Option+F",
      "Cmd+Option+R",
    ],
  },
  {
    page: "Safari, https://support.apple.com/guide/safari/keyboard-and-other-shortcuts-cpsh003/mac",
    keys: ["Control+Cmd+1", "Control+Cmd+2"],
  },
  {
    page: "macOS, https://support.apple.com/en-us/102650, outside its Finder section (the keys that act in a browser window)",
    keys: [
      "Option+Cmd+H",
      "Option+Cmd+M",
      "Option+Cmd+W",
      "Option+Cmd+D",
      "Option+Cmd+F",
      "Option+Cmd+T",
      "Option+Cmd+C",
      "Option+Cmd+V",
      "Option+Cmd+I",
      "Option+Shift+Cmd+Q",
      "Option+Shift+Cmd+V",
      "Control+Cmd+F",
      "Control+Cmd+Q",
      "Control+Cmd+D",
      "Control+Option+Cmd+8",
    ],
  },
];

/** The macOS page's Finder section binds Option+Cmd+Y, a Quick Look slideshow of the selected
 *  files, which acts in the Finder alone: named here, and not counted among the keys Define's
 *  key avoids. */
const FINDER_ONLY_KEY = {
  key: "Option+Cmd+Y",
  page: "macOS, https://support.apple.com/en-us/102650, its Finder section",
} as const;

/** One press: its modifiers, sorted, and its key, lower case, as `Alt+Meta+y`. */
type Press = string;

/** The modifiers each page and each keymap writes, by the key the browser reports. */
const MODIFIERS: Readonly<Record<string, readonly string[]>> = {
  $mod: ["Control", "Meta"],
  Mod: ["Control", "Meta"],
  Alt: ["Alt"],
  Cmd: ["Meta"],
  Control: ["Control"],
  Ctrl: ["Control"],
  Meta: ["Meta"],
  Option: ["Alt"],
  Shift: ["Shift"],
};

/** The presses `key` names, its parts split on `separator`: two for a `$mod` (Control off a Mac,
 *  Meta on one), one otherwise, and none for a part that names no modifier this table knows. */
function pressesOf(key: string, separator: "+" | "-"): Press[] {
  const parts = key.split(separator);
  const last = parts.pop();
  if (last === undefined || last === "" || parts.length === 0) return [];
  let presses: string[][] = [[]];
  for (const part of parts) {
    const choices = MODIFIERS[part];
    if (choices === undefined) return [];
    presses = presses.flatMap((held) => choices.map((modifier) => [...held, modifier]));
  }
  return presses.map((held) => [...new Set(held)].sort().concat(last.toLowerCase()).join("+"));
}

/** Every string a file holds that names a modified key in the form `pattern` matches, with its
 *  file, its comments taken out first. */
function modifiedKeysIn(
  root: string,
  pattern: RegExp,
  separator: "+" | "-"
): { readonly file: string; readonly key: string; readonly presses: Press[] }[] {
  const found: { file: string; key: string; presses: Press[] }[] = [];
  for (const entry of readdirSync(root, { recursive: true })) {
    const file = String(entry);
    if (!/\.tsx?$/.test(file) || /\.test\.tsx?$/.test(file) || file.includes("__tests__")) {
      continue;
    }
    const source = stripComments(readFileSync(join(root, file), "utf8"), file);
    for (const match of source.matchAll(pattern)) {
      const key = match[2] ?? "";
      found.push({ file, key, presses: pressesOf(key, separator) });
    }
  }
  return found;
}

// Define in a document's edit view is Ctrl+Alt+Y, Cmd+Alt+Y on a Mac: `doc/ProofDocument.tsx`'s
// `define-selection-in-editor`, `$mod+Alt+y`. No
// other binding of the app, and no key of the document editor's own keymaps, may take that press,
// and no browser or macOS takes it in a browser window before the page hears it.
test("Define's modified key binds nothing else and is no browser's or macOS's key", () => {
  const define = new Set(pressesOf("$mod+Alt+y", "+"));
  expect([...define].sort()).toEqual(["Alt+Control+y", "Alt+Meta+y"]);

  // Every modified key the app's sources name, as the keymap reads one (`$mod+Alt+y`).
  const web = modifiedKeysIn(
    join(import.meta.dir, "..", ".."),
    /(["'`])((?:\$mod|Control|Ctrl|Meta|Alt|Shift)(?:\+[^"'`\s+]+)+)\1/g,
    "+"
  );
  expect(web.length, "the scan found none of the app's modified keys").toBeGreaterThan(0);
  expect(
    web
      .filter(({ presses }) => presses.some((press) => define.has(press)))
      .map(({ file, key }) => ({ file, key }))
  ).toEqual([{ file: join("features", "doc", "ProofDocument.tsx"), key: "$mod+Alt+y" }]);

  // Every key the document editor's own keymaps name, as ProseMirror reads one (`Mod-Alt-y`).
  const editor = modifiedKeysIn(
    join(import.meta.dir, "..", "..", "..", "..", "..", "proof-editor", "src"),
    /(["'`])((?:Mod|Ctrl|Control|Cmd|Meta|Alt|Shift)(?:-[^"'`\s-]+)+)\1/g,
    "-"
  );
  expect(
    editor
      .filter(({ presses }) => presses.some((press) => define.has(press)))
      .map(({ file, key }) => ({ file, key }))
  ).toEqual([]);

  // No browser's or macOS's key, row by row.
  for (const { keys, page } of BROWSER_AND_MACOS_KEYS) {
    for (const key of keys) {
      const presses = pressesOf(key, "+");
      expect(presses, `${page}: ${key} names a modifier this table does not know`).toHaveLength(1);
      expect(
        presses.filter((press) => define.has(press)),
        `${page}: ${key} is Define's key`
      ).toEqual([]);
    }
  }
  // The Finder's Option+Cmd+Y is the Mac's press of Define's key, and acts in the Finder alone.
  expect(pressesOf(FINDER_ONLY_KEY.key, "+"), FINDER_ONLY_KEY.page).toEqual(["Alt+Meta+y"]);
});
