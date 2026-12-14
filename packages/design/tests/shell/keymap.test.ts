import { expect, test } from "bun:test";
import {
  ALT_KEY_LABEL,
  appKeymap,
  createKeymap,
  DIALOG_SCOPE,
  type KeyBinding,
  type Keymap,
  keyTokens,
  MOD_KEY_LABEL,
  PANEL_ATTRIBUTE,
  type ShortcutEffect,
  useKeymap,
} from "@legion/design/shell/keymap";

import { pressAsInputMethod } from "@legion/design/testing/input-method-keys";
import { renderHook } from "@testing-library/react";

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

test("? matches the shifted character and $mod matches the platform's command key, never a bare key", () => {
  const { keymap, press } = harness();
  const help = binding("help", "?");
  const search = binding("search", "$mod+k");
  const pin = binding("pin", "Shift+P");
  const priority = binding("priority", "p");
  keymap.register("global", [
    help.definition,
    search.definition,
    pin.definition,
    priority.definition,
  ]);

  expect(press("?", { shiftKey: true })).toBe(true);
  expect(press("/")).toBe(false);
  expect(help.fired()).toBe(1);

  // Away from a Mac `$mod` is Control alone; a row below reads both platforms.
  press("k", { ctrlKey: true });
  expect(press("k")).toBe(false);
  expect(search.fired()).toBe(1);

  press("P", { shiftKey: true });
  press("p");
  expect(pin.fired()).toBe(1);
  expect(priority.fired()).toBe(1);
});

test("$mod+Alt+m preserves AltGr typing away from a Mac and matches Option's physical M key on one", () => {
  const nonMac = harness();
  const nonMacComment = binding("comment", "$mod+Alt+m");
  nonMac.keymap.register("global", [nonMacComment.definition]);

  expect(nonMac.press("m", { altKey: true, code: "KeyM", ctrlKey: true })).toBe(true);
  // German AltGr+M is Ctrl+Alt with this µ key/code pair: it remains character input.
  expect(nonMac.press("µ", { altKey: true, code: "KeyM", ctrlKey: true })).toBe(false);
  // AZERTY puts M where QWERTY has `;`: the character still matches.
  expect(nonMac.press("m", { altKey: true, code: "Semicolon", ctrlKey: true })).toBe(true);
  expect(nonMacComment.fired()).toBe(2);

  const mac = harness(true);
  const macComment = binding("comment", "$mod+Alt+m");
  mac.keymap.register("global", [macComment.definition]);
  // Option turns M into µ on a Mac, so the character alone never names the chord there.
  expect(mac.press("µ", { altKey: true, code: "KeyM", metaKey: true })).toBe(true);
  expect(macComment.fired()).toBe(1);
});

// `$mod` is Cmd on a Mac and Control elsewhere, as tinykeys reads it. A Mac's text field keeps
// Control+K, which deletes to the end of the line, so there `$mod+k` leaves Control+K to the
// field, even for a binding that fires while the reader types.
test("$mod+k fires on Cmd+K and not on Control+K on a Mac, and on Control+K and not on Cmd+K elsewhere", () => {
  const field = document.createElement("input");
  document.body.appendChild(field);
  try {
    const mac = harness(true);
    const macSearch = binding("search", "$mod+k", { inEditable: true });
    mac.keymap.register("global", [macSearch.definition]);
    expect(mac.press("k", { ctrlKey: true, target: field }), "Control+K on a Mac").toBe(false);
    expect(mac.press("k", { metaKey: true, target: field }), "Cmd+K on a Mac").toBe(true);
    expect(macSearch.fired()).toBe(1);

    const other = harness();
    const otherSearch = binding("search", "$mod+k", { inEditable: true });
    other.keymap.register("global", [otherSearch.definition]);
    expect(other.press("k", { metaKey: true, target: field }), "Meta+K elsewhere").toBe(false);
    expect(other.press("k", { ctrlKey: true, target: field }), "Control+K elsewhere").toBe(true);
    expect(otherSearch.fired()).toBe(1);
  } finally {
    field.remove();
  }
});

test("$mod+Alt+m wants both modifiers: Control, Command, Option or Shift alone never runs it", () => {
  const { keymap, press } = harness();
  const comment = binding("comment", "$mod+Alt+m");
  keymap.register("global", [comment.definition]);

  expect(press("m", { code: "KeyM", ctrlKey: true })).toBe(false);
  expect(press("m", { code: "KeyM", metaKey: true })).toBe(false);
  expect(press("µ", { altKey: true, code: "KeyM" })).toBe(false);
  expect(press("M", { code: "KeyM", shiftKey: true })).toBe(false);
  expect(press("m", { code: "KeyM" })).toBe(false);
  expect(press("M", { altKey: true, code: "KeyM", ctrlKey: true, shiftKey: true })).toBe(false);
  // Another key under the same modifiers.
  expect(press("n", { altKey: true, code: "KeyN", ctrlKey: true })).toBe(false);
  expect(comment.fired()).toBe(0);
});

test("a combo without Alt matches by the character alone, so a layout that moves a letter moves its key", () => {
  const { keymap, press } = harness();
  const priority = binding("priority", "p");
  const pin = binding("pin", "Shift+P");
  const search = binding("search", "$mod+k");
  const p0 = binding("p0", "0");
  keymap.register("global", [
    priority.definition,
    pin.definition,
    search.definition,
    p0.definition,
  ]);

  // Dvorak types `l` on the key QWERTY calls P: that press is `l`, not `p`.
  expect(press("l", { code: "KeyP" })).toBe(false);
  expect(press("p", { code: "KeyR" })).toBe(true);
  expect(press("P", { code: "KeyR", shiftKey: true })).toBe(true);
  expect(press("k", { code: "KeyV", ctrlKey: true })).toBe(true);
  expect(press("k", { code: "KeyK", ctrlKey: true })).toBe(true);
  // AZERTY's top row types `à` unshifted where QWERTY has 0.
  expect(press("à", { code: "Digit0" })).toBe(false);
  expect(press("0", { code: "Digit0", shiftKey: true })).toBe(true);
  expect(priority.fired()).toBe(1);
  expect(pin.fired()).toBe(1);
  expect(search.fired()).toBe(2);
  expect(p0.fired()).toBe(1);
});

test("a chord fires within the timeout, shows its pending prefix, and expires after 1000 ms", () => {
  const { advance, keymap, press } = harness();
  const inbox = binding("go-inbox", "g i");
  keymap.register("global", [inbox.definition]);

  expect(press("g")).toBe(true);
  expect(keymap.pending()).toBe("g");
  advance(999);
  press("i");
  expect(inbox.fired()).toBe(1);
  expect(keymap.pending()).toBe("");

  press("g");
  advance(1000);
  expect(keymap.pending()).toBe("");
  expect(press("i")).toBe(false);
  expect(inbox.fired()).toBe(1);
});

// The page's watches over the reader's place read a key the registry acts on by what its binding
// declares, before the registry's own listener answers it (`@legion/design/shell/readers-scroll`):
// so the reading has to be the registry's own resolution - the chord, the scope, `when()`, a
// field - and has to run nothing and move no chord on.
test("effectOf reads a press as the binding it would run declares, and runs nothing", () => {
  const { keymap, press } = harness();
  const status = binding("status", "s", { effect: "moves the reader" });
  const priority = binding("set-priority", "1");
  const tab = binding("tab-conversation", "t c", { effect: "moves the reader" });
  const hidden = binding("hidden", "h", { effect: "moves the reader", when: () => false });
  keymap.register("global", [
    status.definition,
    priority.definition,
    tab.definition,
    hidden.definition,
  ]);
  const effectOf = (key: string, init: KeyboardEventInit & { target?: Element } = {}) => {
    const { target = document.body, ...held } = init;
    const event = new KeyboardEvent("keydown", { key, ...held });
    Object.defineProperty(event, "target", { value: target });
    return keymap.effectOf(event);
  };
  const field = document.createElement("textarea");

  expect({
    "a binding moving nothing": effectOf("1"),
    "a binding moving the reader": effectOf("s"),
    "a binding whose when() is false": effectOf("h"),
    "a chord's first key": effectOf("t"),
    "a key typed into a field": effectOf("s", { target: field }),
    "a key with no binding": effectOf("q"),
    "a modifier": effectOf("Shift"),
  }).toEqual({
    "a binding moving nothing": "moves nothing",
    "a binding moving the reader": "moves the reader",
    "a binding whose when() is false": undefined,
    "a chord's first key": "moves nothing",
    "a key typed into a field": undefined,
    "a key with no binding": undefined,
    "a modifier": undefined,
  });
  expect(status.fired() + priority.fired() + tab.fired()).toBe(0);
  expect(keymap.pending()).toBe("");

  // With the chord's first key pressed, the key that completes it reads as the chord's binding.
  press("t");
  expect(effectOf("c")).toBe("moves the reader");
  expect(tab.fired()).toBe(0);
  expect(keymap.pending()).toBe("t");
});

// `effectOf` passes over an input method's key as `handleKeyDown` does: an Escape that drops a
// candidate in the row editor runs no binding, so a watch that reads the press by its binding
// (`shell/readers-scroll.ts`) must not read it as the row's `tree-leave-caret`, which moves the reader.
test("effectOf reads an input method's key, marked composing or sent with keyCode 229, as no binding's", () => {
  const { keymap } = harness();
  const leave = binding("tree-leave-caret", "Escape", {
    effect: "moves the reader",
    inEditable: true,
  });
  keymap.register("global", [leave.definition]);
  const field = document.createElement("textarea");
  const effectOf = (init: KeyboardEventInit) => {
    const event = new KeyboardEvent("keydown", { key: "Escape", ...init });
    Object.defineProperty(event, "target", { value: field });
    return keymap.effectOf(event);
  };

  expect({
    composing: effectOf({ isComposing: true }),
    plain: effectOf({}),
    safari: effectOf({ isComposing: false, keyCode: 229 }),
  }).toEqual({ composing: undefined, plain: "moves the reader", safari: undefined });
  expect(leave.fired()).toBe(0);
});

// A component that stays mounted may declare what its key does and what it is called by its own
// state - the Inbox's `y` by whether it lists or reads - with the key and its id unchanged: the
// press and `?` read the binding as the component's newest render declares it.
test("useKeymap reads a binding's effect and label as the newest render declares them", () => {
  const declared = (effect: ShortcutEffect, label: string): KeyBinding => ({
    effect,
    id: "copy-ref",
    keys: "y",
    label,
    run: () => {},
  });
  const read = () => ({
    effect: appKeymap.effectOf(new KeyboardEvent("keydown", { key: "y" })),
    label: appKeymap.describe().find((entry) => entry.id === "copy-ref")?.label,
  });
  const view = renderHook(({ binding }) => useKeymap("global", [binding]), {
    initialProps: { binding: declared("moves the reader", "Copy the row's reference") },
  });
  try {
    expect(read()).toEqual({ effect: "moves the reader", label: "Copy the row's reference" });
    view.rerender({ binding: declared("moves nothing", "Copy the ask's reference") });
    expect(read()).toEqual({ effect: "moves nothing", label: "Copy the ask's reference" });
  } finally {
    view.unmount();
  }
});

test("a key that does not continue the chord is read afresh on its own", () => {
  const { keymap, press } = harness();
  const inbox = binding("go-inbox", "g i");
  const next = binding("next", "j");
  keymap.register("global", [inbox.definition, next.definition]);

  press("g");
  press("j");
  expect(next.fired()).toBe(1);
  expect(keymap.pending()).toBe("");
});

// Two keys are one press only as the platform reads `$mod`: on a Mac `$mod+k` is Cmd+K, so
// `Meta+k x` begins with it and `Control+k x` does not; elsewhere the other way round.
test("a prefix is read by the platform's $mod: Meta+k x begins $mod+k on a Mac, and Control+k x elsewhere", () => {
  for (const [isMac, begins, other] of [
    [true, "Meta+k x", "Control+k x"],
    [false, "Control+k x", "Meta+k x"],
  ] as const) {
    const { keymap } = harness(isMac);
    keymap.register("global", [binding("search", "$mod+k").definition]);
    expect(
      () => keymap.register("global", [binding("other", other).definition]),
      `${other}, isMac ${isMac}`
    ).not.toThrow();
    expect(
      () => keymap.register("global", [binding("begins", begins).definition]),
      `${begins}, isMac ${isMac}`
    ).toThrow(/prefix/);
  }
});

test("two bindings of one register call throw in strict mode when one sequence begins the other", () => {
  const { keymap } = harness();

  expect(() =>
    keymap.register("global", [binding("g", "g").definition, binding("go-inbox", "g i").definition])
  ).toThrow(/prefix/);
});

test("each key of a binding is checked: a strict prefix of its second key throws in strict mode", () => {
  const { keymap } = harness();
  keymap.register("global", [binding("next-or-inbox", ["j", "g i"]).definition]);

  expect(() => keymap.register("global", [binding("g", "g").definition])).toThrow(/prefix/);
});

test("only inEditable bindings fire while an input, textarea, select, or contentEditable has focus", () => {
  const { keymap, press } = harness();
  const next = binding("next", "j");
  const search = binding("search", "$mod+k", { inEditable: true });
  keymap.register("global", [next.definition, search.definition]);

  const editables = ["input", "textarea", "select"].map((tag) => document.createElement(tag));
  const editor = document.createElement("div");
  editor.contentEditable = "true";
  editables.push(editor);
  const button = document.createElement("button");
  for (const element of [...editables, button]) {
    document.body.appendChild(element);
  }
  try {
    for (const target of editables) {
      expect(press("j", { target })).toBe(false);
      expect(press("k", { ctrlKey: true, target })).toBe(true);
    }
    expect(next.fired()).toBe(0);
    expect(search.fired()).toBe(editables.length);
    expect(press("j", { target: button })).toBe(true);
    expect(next.fired()).toBe(1);
  } finally {
    for (const element of [...editables, button]) {
      element.remove();
    }
  }
});

test("a checkbox, radio or button takes no text, so single keys still fire while one has focus", () => {
  const { keymap, press } = harness();
  const next = binding("next", "j");
  keymap.register("global", [next.definition]);

  const typed = (type: string) => {
    const input = document.createElement("input");
    input.type = type;
    return input;
  };
  const shortcutTargets = [typed("checkbox"), typed("radio"), typed("button")];
  const typing = [typed("text"), typed("search"), typed("unknown-becomes-text")];
  for (const element of [...shortcutTargets, ...typing]) {
    document.body.appendChild(element);
  }
  try {
    for (const target of shortcutTargets) {
      expect(press("j", { target })).toBe(true);
    }
    expect(next.fired()).toBe(shortcutTargets.length);
    for (const target of typing) {
      expect(press("j", { target })).toBe(false);
    }
    expect(next.fired()).toBe(shortcutTargets.length);
  } finally {
    for (const element of [...shortcutTargets, ...typing]) {
      element.remove();
    }
  }
});

/** An open panel as `AnchoredPanel` draws one: an element carrying the keymap's mark, holding the
 *  controls a panel holds - the display menu's radio, a filter panel's checkbox and buttons - one
 *  of them inside a group. The panel itself takes the focus where it holds no control. */
function openPanel(): { controls: HTMLElement[]; panel: HTMLElement; radio: HTMLInputElement } {
  const panel = document.createElement("div");
  panel.setAttribute(PANEL_ATTRIBUTE, "");
  panel.tabIndex = -1;
  const typed = (type: string) => {
    const input = document.createElement("input");
    input.type = type;
    return input;
  };
  const radio = typed("radio");
  const checkbox = typed("checkbox");
  const button = typed("button");
  const group = document.createElement("fieldset");
  const grouped = document.createElement("button");
  group.appendChild(grouped);
  panel.append(radio, checkbox, button, group);
  document.body.appendChild(panel);
  return { controls: [radio, checkbox, button, grouped], panel, radio };
}

// The display menu and the filter panels draw radios and checkboxes, which take no text, so
// nothing but the keymap keeps a page's single keys from them: with a panel open, `j` on its
// radio must not walk the table behind it.
test("a key pressed anywhere inside an open panel fires only inEditable bindings, whatever control of it holds the focus", () => {
  const { keymap, press } = harness();
  const next = binding("next", "j");
  const search = binding("search", "$mod+k", { inEditable: true });
  keymap.register("global", [next.definition, search.definition]);
  const { controls, panel } = openPanel();
  try {
    for (const target of [panel, ...controls]) {
      expect(press("j", { target }), `j on ${target.outerHTML}`).toBe(false);
      expect(press("k", { ctrlKey: true, target }), `$mod+k on ${target.outerHTML}`).toBe(true);
    }
    expect(next.fired()).toBe(0);
    expect(search.fired()).toBe(controls.length + 1);
  } finally {
    panel.remove();
  }
});

test("only a key pressed inside a panel is masked: a panel standing open with the focus on the page leaves the page's keys alone", () => {
  const { keymap, press } = harness();
  const next = binding("next", "j");
  keymap.register("global", [next.definition]);
  const { panel, radio } = openPanel();
  const onPage = document.createElement("input");
  onPage.type = "radio";
  document.body.appendChild(onPage);
  try {
    expect(press("j"), "j on the body").toBe(true);
    expect(press("j", { target: onPage }), "j on a radio of the page").toBe(true);
    expect(next.fired()).toBe(2);
    expect(press("j", { target: radio }), "j on the panel's radio").toBe(false);
    expect(next.fired()).toBe(2);
  } finally {
    panel.remove();
    onPage.remove();
  }
});

// An option list's trigger is a plain button, which would let a page's single keys through, so
// a digit on the issue header's Assignee would write the priority. Closed or open, the trigger
// takes a select's keys.
test("a key pressed on an option list's trigger fires only inEditable bindings, open or closed", () => {
  const { keymap, press } = harness();
  const next = binding("next", "j");
  const digit = binding("digit", "2");
  const search = binding("search", "$mod+k", { inEditable: true });
  keymap.register("global", [next.definition, digit.definition, search.definition]);
  const trigger = document.createElement("button");
  trigger.type = "button";
  trigger.setAttribute("aria-haspopup", "listbox");
  const panelTrigger = document.createElement("button");
  panelTrigger.type = "button";
  panelTrigger.setAttribute("aria-haspopup", "dialog");
  document.body.append(trigger, panelTrigger);
  try {
    for (const expanded of ["false", "true"]) {
      trigger.setAttribute("aria-expanded", expanded);
      expect(press("j", { target: trigger }), `j, expanded ${expanded}`).toBe(false);
      expect(press("2", { target: trigger }), `2, expanded ${expanded}`).toBe(false);
      expect(press("k", { ctrlKey: true, target: trigger }), "$mod+k").toBe(true);
    }
    expect(next.fired()).toBe(0);
    expect(digit.fired()).toBe(0);
    expect(search.fired()).toBe(2);
    // A trigger that opens a dialog - a filter panel's, the display menu's - is a plain button.
    expect(press("j", { target: panelTrigger }), "j on a panel's trigger").toBe(true);
    expect(next.fired()).toBe(1);
  } finally {
    trigger.remove();
    panelTrigger.remove();
  }
});

// An input method's key acts on nothing of the page's: one pressed in a composition, marked
// `isComposing`, and the one that ends it, which Safari sends unmarked with keyCode 229 (WebKit bug
// 165004). The registry leaves both alone, and the same key unmarked fires its binding.
test("an already-handled key (defaultPrevented) or an input method's, marked composing or sent with keyCode 229, is left alone", () => {
  const { keymap, press } = harness();
  const next = binding("next", "j");
  keymap.register("global", [next.definition]);
  const swallow = (event: Event) => event.preventDefault();
  document.body.addEventListener("keydown", swallow);
  try {
    press("j");
    expect(next.fired()).toBe(0);
  } finally {
    document.body.removeEventListener("keydown", swallow);
  }
  // The registry hears the page's keys on the window, as `KeymapProvider` binds it.
  const hear = (event: KeyboardEvent) => keymap.handleKeyDown(event);
  window.addEventListener("keydown", hear);
  try {
    expect(
      pressAsInputMethod(document.body, "j", { beforePlain: () => expect(next.fired()).toBe(0) })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(next.fired()).toBe(1);
  } finally {
    window.removeEventListener("keydown", hear);
  }
});

test("running an action fires its binding once with a keydown carrying its first key", () => {
  const { keymap } = harness();
  const fired: string[] = [];
  keymap.register("global", [
    {
      effect: "moves nothing",
      id: "snooze",
      keys: "s",
      label: "Snooze",
      run: (event) => fired.push(`snooze:${event.key}`),
    },
    {
      effect: "moves nothing",
      id: "close",
      keys: [],
      label: "Close issue",
      run: (event) => fired.push(`close:${event.key}`),
    },
  ]);

  for (const action of keymap.actions()) {
    action.run();
  }

  // Sorted, so the assertion is about which key each binding received and that each ran once,
  // not about the row order `actions()` chose (pinned by its own test above).
  expect([...fired].sort()).toEqual(["close:", "snooze:s"]);
});

test("rows within a scope read alphabetically, a lowercase word among capitalised ones included", () => {
  const { keymap } = harness();
  keymap.register("global", [
    binding("go-settings", "g s", { label: "Go to Settings" }).definition,
    binding("go-project", "g p", { label: "Go to project…" }).definition,
    binding("go-inbox", "g i", { label: "Go to Inbox" }).definition,
  ]);

  expect(keymap.actions().map((action) => action.label)).toEqual([
    "Go to Inbox",
    "Go to project…",
    "Go to Settings",
  ]);
});

test("conflicts reads `$mod` as the Control or Meta press it matches, and each key of a binding", () => {
  const { keymap } = harness();
  keymap.register("global", [
    { effect: "moves nothing", id: "search", keys: "$mod+k", label: "Search", run: () => {} },
  ]);
  keymap.register("global", [
    {
      effect: "moves nothing",
      id: "other",
      keys: ["x", "Control+k"],
      label: "Other",
      run: () => {},
    },
  ]);
  keymap.register("global", [
    { effect: "moves nothing", id: "chord", keys: "g k", label: "Chord", run: () => {} },
  ]);
  expect(keymap.conflicts()).toEqual([
    { first: "search", keys: "$mod+k", scope: "global", second: "other" },
  ]);
});

test("a fallback binding takes the press only where no other binding of its scope does, and is no conflict", () => {
  const { keymap, press } = harness();
  const ran: string[] = [];
  let rowHeld = true;
  keymap.pushScope(DIALOG_SCOPE);
  // Registered first, as a dialog registers its Close before what it holds mounts.
  keymap.register(DIALOG_SCOPE, [
    {
      effect: "moves nothing",
      fallback: true,
      id: "dialog.close",
      inEditable: true,
      keys: "Escape",
      label: "Close dialog",
      run: () => ran.push("close"),
    },
  ]);
  keymap.register(DIALOG_SCOPE, [
    {
      effect: "moves nothing",
      id: "back",
      inEditable: true,
      keys: "Escape",
      label: "Back to the row",
      run: () => ran.push("back"),
      when: () => rowHeld,
    },
  ]);
  expect(keymap.conflicts()).toEqual([]);
  expect(press("Escape")).toBe(true);
  rowHeld = false;
  expect(press("Escape")).toBe(true);
  expect(ran).toEqual(["back", "close"]);
});

test("keyTokens formats each step of a chord as plain strings with modifier and key glyphs", () => {
  expect(keyTokens("$mod+Alt+y")).toEqual([`${MOD_KEY_LABEL}+${ALT_KEY_LABEL}+y`]);
  expect(keyTokens("g g")).toEqual(["g", "g"]);
  expect(keyTokens("ArrowDown Escape")).toEqual(["↓", "Esc"]);
});
