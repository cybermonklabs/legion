import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { render, renderHook } from "@testing-library/react";
import { createElement } from "react";
import { MemoryRouter } from "react-router-dom";
import * as ts from "typescript";
import { pressAsInputMethod } from "../__tests__/input-method-keys";
import { stripComments } from "../__tests__/strip-comments";
import { PANEL_ATTRIBUTE } from "../components/panel-attribute";
import { askCardLeadKeys, registerAskCard, useAskCardKeys } from "../features/inbox/ask-card-keys";
import { KeyboardShortcutsSection } from "../features/settings/KeyboardShortcutsSection";
import {
  ALT_KEY_LABEL,
  appKeymap,
  createKeymap,
  DIALOG_SCOPE,
  type KeyBinding,
  type Keymap,
  keyTokens,
  MOD_KEY_LABEL,
  type ShortcutEffect,
  takesPageKeys,
  useKeymap,
} from "./keymap";
import { keysOfAction } from "./keymap-catalogue";
import { refusalOf } from "./keymap-refusal";

test("only the editable link action owns Alt+Enter, and the action can be rebound", () => {
  expect(keysOfAction("document.open-link", {})).toEqual(["Alt+Enter"]);
  expect(refusalOf("document.open-link", ["Alt+Enter"], {})).toMatchObject({ kind: "accepted" });
  const remapped = { "document.open-link": ["Alt+F8"] };
  expect(refusalOf("document.open-link", ["Alt+F8"], {})).toMatchObject({ kind: "accepted" });
  expect(keysOfAction("document.open-link", remapped)).toEqual(["Alt+F8"]);
  expect(refusalOf("global.go-inbox", ["Alt+Enter"], remapped)).toMatchObject({
    kind: "refused",
    other: "document.open-link",
  });
});

interface Harness {
  advance: (ms: number) => void;
  keymap: Keymap;
  press: (
    key: string,
    init?: KeyboardEventInit & { pressedAt?: number; target?: Element }
  ) => boolean;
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
    press: (key, { pressedAt = now, target = document.body, ...init } = {}) => {
      const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...init });
      Object.defineProperty(event, "timeStamp", { value: pressedAt });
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

  press("k", { ctrlKey: true });
  expect(press("k")).toBe(false);
  expect(search.fired()).toBe(1);

  press("P", { shiftKey: true });
  press("p");
  expect(pin.fired()).toBe(1);
  expect(priority.fired()).toBe(1);
});

test("a held shortcut that opens a reply field types nothing until a fresh key press", () => {
  const { keymap, press } = harness();
  const reply = document.createElement("textarea");
  document.body.appendChild(reply);
  const action = binding("reply", "r", {
    effect: "moves the reader",
    run: () => reply.focus(),
    suppressRepeat: true,
  });
  keymap.register("inbox", [action.definition]);
  keymap.pushScope("inbox");
  try {
    expect(press("r", { code: "KeyR" })).toBe(true);
    expect(reply).toHaveFocus();
    expect(press("r", { code: "KeyR", repeat: true, target: reply })).toBe(true);
    expect(press("r", { code: "KeyR", target: reply })).toBe(false);
    expect(press("r", { code: "KeyR", repeat: true, target: reply })).toBe(false);
  } finally {
    reply.remove();
  }
});

test("$mod+Alt+m preserves AltGr typing away from a Mac and matches Option's physical M key on one", () => {
  const nonMac = harness();
  const nonMacComment = binding("comment", "$mod+Alt+m");
  nonMac.keymap.register("global", [nonMacComment.definition]);

  expect(nonMac.press("m", { altKey: true, code: "KeyM", ctrlKey: true })).toBe(true);
  expect(nonMac.press("µ", { altKey: true, code: "KeyM", ctrlKey: true })).toBe(false);
  expect(nonMac.press("m", { altKey: true, code: "Semicolon", ctrlKey: true })).toBe(true);
  expect(nonMacComment.fired()).toBe(2);

  const mac = harness(true);
  const macComment = binding("comment", "$mod+Alt+m");
  mac.keymap.register("global", [macComment.definition]);
  expect(mac.press("µ", { altKey: true, code: "KeyM", metaKey: true })).toBe(true);
  expect(macComment.fired()).toBe(1);
});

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

  expect(press("l", { code: "KeyP" })).toBe(false);
  expect(press("p", { code: "KeyR" })).toBe(true);
  expect(press("P", { code: "KeyR", shiftKey: true })).toBe(true);
  expect(press("k", { code: "KeyV", ctrlKey: true })).toBe(true);
  expect(press("k", { code: "KeyK", ctrlKey: true })).toBe(true);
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

test("a second key pressed within 1000 ms completes the chord, also when a busy page hears it only after the chord has lapsed", () => {
  const { advance, keymap, press } = harness();
  const inbox = binding("go-inbox", "g i");
  const alone = binding("alone", "x");
  keymap.register("global", [inbox.definition, alone.definition]);

  press("g", { pressedAt: 0 });
  advance(1500);
  expect(keymap.pending()).toBe("");
  expect(press("i", { pressedAt: 999 })).toBe(true);
  expect(inbox.fired()).toBe(1);
  expect(press("i", { pressedAt: 999 })).toBe(false);

  press("g", { pressedAt: 1500 });
  advance(1500);
  expect(press("i", { pressedAt: 2500 })).toBe(false);

  press("g", { pressedAt: 3000 });
  advance(1500);
  press("x", { pressedAt: 3100 });
  expect(alone.fired()).toBe(1);
  expect(press("i", { pressedAt: 3200 })).toBe(false);

  press("g", { pressedAt: 4500 });
  advance(1500);
  keymap.dropPending();
  expect(press("i", { pressedAt: 4600 })).toBe(false);
  expect(inbox.fired()).toBe(1);
});

test("a key that the page takes itself after the chord has lapsed ends the chord, so the next key acts alone", () => {
  const { advance, keymap, press } = harness();
  const conversation = binding("conversation", "t c");
  const create = binding("create", "c");
  keymap.register("global", [conversation.definition, create.definition]);
  const filter = document.createElement("div");
  filter.addEventListener("keydown", (event) => event.preventDefault());

  press("t", { pressedAt: 0 });
  advance(1500);
  press("k", { pressedAt: 400, target: filter });
  press("c", { pressedAt: 800 });
  expect(create.fired()).toBe(1);
  expect(conversation.fired()).toBe(0);
});

test("the pending keys tell a listener each time they change, and a key outside a chord tells it nothing", () => {
  const { advance, keymap, press } = harness();
  const inbox = binding("go-inbox", "g i");
  keymap.register("global", [inbox.definition, binding("status", "s").definition]);
  const heard: string[] = [];
  const leave = keymap.subscribe(() => heard.push(keymap.pending()));

  press("s");
  press("q");
  expect(heard).toEqual([]);
  press("g");
  press("g");
  press("i");
  expect(heard).toEqual(["g", ""]);
  press("g");
  advance(1000);
  expect(heard.slice(2)).toEqual(["g", ""]);
  press("i", { pressedAt: 999 });
  expect(inbox.fired(), "the late second key did not complete the chord").toBe(2);
  expect(heard, "the mark went with the time and not again with the late key").toHaveLength(4);

  leave();
  press("g");
  expect(heard).toHaveLength(4);
});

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

  press("t");
  expect(effectOf("c")).toBe("moves the reader");
  expect(tab.fired()).toBe(0);
  expect(keymap.pending()).toBe("t");
});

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

test("presses that complete a key whose binding does not apply run nothing, not their last key read alone", () => {
  const { keymap, press } = harness();
  const reply = binding("reply", "u a", { when: () => false });
  const approve = binding("approve", "a");
  keymap.register("global", [reply.definition, approve.definition]);

  expect(press("u")).toBe(true);
  expect(keymap.pending()).toBe("u");
  press("a");
  expect(reply.fired()).toBe(0);
  expect(approve.fired()).toBe(0);
  expect(keymap.pending()).toBe("");

  expect(press("a")).toBe(true);
  expect(approve.fired()).toBe(1);
});

test("actionsOfPress reads presses that complete a key as that key's, not their last key read alone", () => {
  const { keymap, press } = harness();
  const reply = binding("reply", "u a", { when: () => false });
  const approve = binding("approve", "a", { catalogueAction: "inbox.approve" });
  keymap.register("global", [reply.definition, approve.definition]);

  press("u");
  expect(keymap.actionsOfPress(new KeyboardEvent("keydown", { key: "a" }))).toEqual([]);
  expect(keymap.actionsOfPress(new KeyboardEvent("keydown", { key: "j" }))).toEqual([]);
});

test("holding the last key of presses that complete a key whose binding does not apply repeats what that press did: nothing", () => {
  const { keymap, press } = harness();
  const approve = binding("approve", "m e", { when: () => false });
  const dismiss = binding("dismiss", "e", { suppressRepeat: true });
  keymap.register("global", [approve.definition, dismiss.definition]);

  expect(press("m", { code: "KeyM" })).toBe(true);
  expect(press("e", { code: "KeyE" })).toBe(false);
  expect(press("e", { code: "KeyE", repeat: true })).toBe(false);
  expect(press("e", { code: "KeyE", repeat: true })).toBe(false);
  expect(approve.fired()).toBe(0);
  expect(dismiss.fired()).toBe(0);

  expect(press("e", { code: "KeyE" })).toBe(true);
  expect(dismiss.fired()).toBe(1);
});

test("actionsOfPress reads a held key whose press completed a key that does not apply as no action's", () => {
  const { keymap, press } = harness();
  const approve = binding("approve", "m e", {
    catalogueAction: "inbox.approve",
    when: () => false,
  });
  const dismiss = binding("dismiss", "e", { catalogueAction: "inbox.dismiss" });
  keymap.register("global", [approve.definition, dismiss.definition]);
  const held = new KeyboardEvent("keydown", { code: "KeyE", key: "e", repeat: true });

  press("m", { code: "KeyM" });
  press("e", { code: "KeyE" });
  expect(keymap.actionsOfPress(held)).toEqual([]);
  expect(keymap.actionsOfPress(new KeyboardEvent("keydown", { code: "KeyE", key: "e" }))).toEqual([
    "inbox.dismiss",
  ]);
});

test("effectOf reads a repeat of a held key whose press the registry read as no binding's: the page's where the page had the press, else moving nothing", () => {
  const { keymap, press } = harness();
  const approve = binding("approve", "m e", { effect: "moves the reader", when: () => false });
  const dismiss = binding("dismiss", "e", { effect: "moves the reader", suppressRepeat: true });
  keymap.register("global", [approve.definition, dismiss.definition]);
  const held = new KeyboardEvent("keydown", { code: "KeyE", key: "e", repeat: true });

  press("m", { code: "KeyM" });
  press("e", { code: "KeyE" });
  expect(keymap.effectOf(held)).toBeUndefined();

  press("e", { code: "KeyE" });
  expect(dismiss.fired()).toBe(1);
  expect(keymap.effectOf(held)).toBe("moves nothing");
});

test("in a text field a key's first press waits for the rest only while its binding applies, so a letter typed there stays", () => {
  const { keymap, press } = harness();
  let applies = false;
  const snooze = binding("snooze", "u p", { inEditable: true, when: () => applies });
  keymap.register("global", [snooze.definition]);
  const field = document.createElement("input");
  document.body.appendChild(field);
  try {
    expect(press("u", { target: field })).toBe(false);
    expect(keymap.pending()).toBe("");
    expect(press("p", { target: field })).toBe(false);
    expect(snooze.fired()).toBe(0);

    expect(press("u")).toBe(true);
    expect(keymap.pending()).toBe("u");
    press("Escape");

    applies = true;
    expect(press("u", { target: field })).toBe(true);
    expect(press("p", { target: field })).toBe(true);
    expect(snooze.fired()).toBe(1);
  } finally {
    field.remove();
  }
});

test("registering a strict prefix of an existing sequence throws in strict mode", () => {
  const { keymap } = harness();
  keymap.register("global", [binding("go-inbox", "g i").definition]);

  expect(() => keymap.register("inbox", [binding("g", "g").definition])).toThrow(/prefix/);
  expect(() => keymap.register("global", [binding("search", "$mod+k").definition])).not.toThrow();
  expect(() => keymap.register("global", [binding("mod-k-x", "Control+k x").definition])).toThrow(
    /prefix/
  );
});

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

test.each([
  ["a native checkbox", '<input type="checkbox">', true],
  ["a native radio", '<input type="radio">', true],
  ["a text box", '<input type="text">', true],
  ["the shared checkbox", '<button role="checkbox"></button>', true],
  ["the shared radio", '<button role="radio"></button>', false],
  ["the shared switch", '<button role="switch"></button>', false],
  ["a button", "<button></button>", false],
  ["a tab", '<button role="tab"></button>', false],
])("%s takes the keys that act on the whole page: %p", (_name, markup, takes) => {
  const holder = document.createElement("div");
  holder.innerHTML = markup;
  expect(takesPageKeys(holder.firstElementChild)).toBe(takes);
});

test("the page keeps its keys while nothing has the focus", () => {
  expect(takesPageKeys(null)).toBe(false);
  expect(takesPageKeys(document.body)).toBe(false);
});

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
    expect(press("j", { target: panelTrigger }), "j on a panel's trigger").toBe(true);
    expect(next.fired()).toBe(1);
  } finally {
    trigger.remove();
    panelTrigger.remove();
  }
});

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

  expect([...fired].sort()).toEqual(["close:", "snooze:s"]);
});

test("a row runs its binding only if the binding still applies when the row is chosen", () => {
  const { keymap } = harness();
  let closed = true;
  const reopen = binding("reopen", [], { label: "Reopen issue", when: () => closed });
  keymap.register("issue", [reopen.definition]);
  keymap.pushScope("issue");
  const [row] = keymap.actions();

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

  unregister();
  row?.run();
  expect(close.fired()).toBe(0);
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
  keymap.register("issue", [
    { effect: "moves nothing", id: "refresh", keys: "r", label: "Refresh", run: () => {} },
  ]);
  keymap.register("ask", [
    { effect: "moves nothing", id: "ask-back", keys: "b", label: "Ask back", run: () => {} },
  ]);
  expect(keymap.conflicts()).toEqual([
    { first: "rewrite", keys: "r", scope: "ask", second: "rewrite" },
  ]);
  cardHeld = false;
  expect(keymap.conflicts()).toEqual([]);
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

function rowKeys() {
  const harnessed = harness();
  const inbox = binding("go-inbox", "g i");
  const spec = binding("tab-spec", "t s");
  const note = binding("page-note", "n");
  const letters = binding("letters", ["g", "i", "n", "q", "r", "s", "t"], { fallback: true });
  const open = binding("open-row", "r");
  const next = binding("next-row", "j");
  harnessed.keymap.register("global", [inbox.definition]);
  harnessed.keymap.register("issue", [spec.definition, note.definition]);
  harnessed.keymap.register("tree", [letters.definition, open.definition, next.definition]);
  harnessed.keymap.pushScope("issue");
  harnessed.keymap.pushScope("tree");
  return { ...harnessed, inbox, letters, next, note, open, spec };
}

test("a fallback of an inner scope leaves a letter that begins an outer scope's chord to that chord, with no conflict; in its own scope it still conflicts", () => {
  const { inbox, keymap, letters, press, spec } = rowKeys();
  expect(press("t")).toBe(true);
  expect(keymap.pending()).toBe("t");
  expect(press("s")).toBe(true);
  expect(press("g")).toBe(true);
  expect(keymap.pending()).toBe("g");
  expect(press("i")).toBe(true);
  expect([spec.fired(), inbox.fired(), letters.fired()]).toEqual([1, 1, 0]);
  expect(keymap.pending()).toBe("");
});

test("in its own scope a fallback's letter that begins a chord waits for the chord's next press, with no conflict; a fallback's chord that a key begins still conflicts", () => {
  const { advance, keymap, press } = harness();
  const edit = binding("edit", "m m");
  const letters = binding("letters", ["m", "x"], { fallback: true });
  expect(() => keymap.register("tree", [edit.definition, letters.definition])).not.toThrow();
  keymap.pushScope("tree");
  expect(press("m")).toBe(true);
  expect(keymap.pending()).toBe("m");
  expect(press("m")).toBe(true);
  expect({ edit: edit.fired(), letters: letters.fired() }).toEqual({ edit: 1, letters: 0 });

  expect(press("m")).toBe(true);
  expect(press("x"), "a press that does not continue the chord is read afresh").toBe(true);
  expect({ edit: edit.fired(), letters: letters.fired() }).toEqual({ edit: 1, letters: 1 });
  expect(press("m")).toBe(true);
  advance(1000);
  expect(keymap.pending()).toBe("");
  expect({ edit: edit.fired(), letters: letters.fired() }).toEqual({ edit: 1, letters: 1 });

  expect(() =>
    keymap.register("tree", [
      binding("next", "j").definition,
      binding("longer-letters", "j z", { fallback: true }).definition,
    ])
  ).toThrow(/prefix/);
});

test("an exact binding of an inner scope still takes its key, over a binding of the same key outside", () => {
  const { keymap, open, press } = rowKeys();
  const outer = binding("page-open", "r");
  keymap.register("issue", [outer.definition]);
  expect(press("r")).toBe(true);
  expect([open.fired(), outer.fired()]).toEqual([1, 0]);
});

test("a letter that no chord begins stays with the inner fallback, and a single-key binding outside does not take it", () => {
  const { letters, note, press } = rowKeys();
  expect(press("q")).toBe(true);
  expect(press("n")).toBe(true);
  expect([letters.fired(), note.fired()]).toEqual([2, 0]);
});

test("after a begun chord, a key that completes nothing is read afresh on its own: the inner fallback takes a letter, the inner scope's own key runs", () => {
  const { keymap, letters, next, note, press, spec } = rowKeys();
  press("t");
  expect(press("q")).toBe(true);
  press("t");
  expect(press("n")).toBe(true);
  expect([letters.fired(), note.fired(), spec.fired()]).toEqual([2, 0, 0]);
  press("t");
  expect(press("j")).toBe(true);
  expect(next.fired()).toBe(1);
  expect(keymap.pending()).toBe("");
});

test("in a text field a letter stays a letter: neither the inner fallback nor an outer chord takes it", () => {
  const { keymap, letters, press, spec } = rowKeys();
  const field = document.body.appendChild(document.createElement("textarea"));
  try {
    expect(press("t", { target: field })).toBe(false);
    expect(press("s", { target: field })).toBe(false);
    expect([letters.fired(), spec.fired()]).toEqual([0, 0]);
    expect(keymap.pending()).toBe("");
  } finally {
    field.remove();
  }
});

test("describe() leaves out a binding marked help: false", () => {
  const { keymap } = harness();
  keymap.register("tree", [
    binding("next", "j").definition,
    binding("letters", ["b", "c"], { fallback: true, help: false }).definition,
  ]);
  expect(keymap.describe().map(({ id }) => id)).toEqual(["next"]);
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

const CARD_KEYS = [
  "r",
  "Shift+R",
  "b",
  "n",
  "a",
  "d",
  "w",
  "1",
  "2",
  "3",
  "4",
  "5",
  "6",
  "7",
  "8",
  "9",
];

function pressInApp(key: string): void {
  const shifted = /^Shift\+([A-Z])$/.exec(key)?.[1];
  const event = new KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    key: shifted ?? key,
    ...(shifted === undefined ? {} : { code: `Key${shifted}`, shiftKey: true }),
  });
  (document.activeElement ?? document.body).dispatchEvent(event);
  appKeymap.handleKeyDown(event);
}

test("no two card bindings can act at once in any scope, and the card's scope takes its keys before the page's", () => {
  const ran: string[] = [];
  const cards = ["first", "second"].map((name) => {
    const element = document.body.appendChild(document.createElement("div"));
    element.setAttribute("data-ask-answering", "");
    element.tabIndex = -1;
    const option = element.appendChild(document.createElement("input"));
    option.type = "radio";
    option.setAttribute("data-ask-option", "");
    option.setAttribute("data-ask-option-key", "1");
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
      rewriteWithInstructions: act("rewrite with instructions"),
      send: act("send"),
      toggleOriginal: act("original"),
    });
    return { box, element, release };
  });
  const hooks = cards.flatMap(({ element }) => {
    const held = () => (element.contains(document.activeElement) ? element : null);
    return (["ask", DIALOG_SCOPE] as const).map((scope) =>
      renderHook(() => useAskCardKeys(held, askCardLeadKeys(held), scope))
    );
  });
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
    for (const focus of [first.element, cards[1]?.element, document.body]) {
      focus?.focus();
      expect(
        appKeymap.conflicts().filter((conflict) => [...CARD_KEYS, "Enter"].includes(conflict.keys))
      ).toEqual([]);
    }
    first.element.focus();
    for (const key of ["r", "Shift+R", "b", "a", "n", "d", "w", "1"]) pressInApp(key);
    pressInApp("Enter");
    expect(ran).toEqual([
      "first rewrite",
      "first rewrite with instructions",
      "first ask back",
      "first hand on",
      "first decline",
      "first define",
      "first original",
      "first option",
    ]);
    expect(document.activeElement).toBe(first.box);
    first.box.blur();
    ran.length = 0;
    pressInApp("r");
    pressInApp("Shift+R");
    pressInApp("Enter");
    expect(ran).toEqual(["page r", "page Shift+R", "page Enter"]);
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

const FINDER_ONLY_KEY = {
  key: "Option+Cmd+Y",
  page: "macOS, https://support.apple.com/en-us/102650, its Finder section",
} as const;

type Press = string;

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

test("Define's modified key binds nothing else and is no browser's or macOS's key", () => {
  const define = new Set(pressesOf("$mod+Alt+y", "+"));
  expect([...define].sort()).toEqual(["Alt+Control+y", "Alt+Meta+y"]);

  const web = modifiedKeysIn(
    join(import.meta.dir, ".."),
    /(["'`])((?:\$mod|Control|Ctrl|Meta|Alt|Shift)(?:\+[^"'`\s+]+)+)\1/g,
    "+"
  );
  expect(web.length, "the scan found none of the app's modified keys").toBeGreaterThan(0);
  expect(
    web
      .filter(({ presses }) => presses.some((press) => define.has(press)))
      .map(({ file, key }) => ({ file, key }))
  ).toEqual([{ file: join("hooks", "keymap-catalogue-document.ts"), key: "$mod+Alt+y" }]);

  const editor = modifiedKeysIn(
    join(import.meta.dir, "..", "..", "..", "..", "proof-editor", "src"),
    /(["'`])((?:Mod|Ctrl|Control|Cmd|Meta|Alt|Shift)(?:-[^"'`\s-]+)+)\1/g,
    "-"
  );
  expect(
    editor
      .filter(({ presses }) => presses.some((press) => define.has(press)))
      .map(({ file, key }) => ({ file, key }))
  ).toEqual([]);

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
  expect(pressesOf(FINDER_ONLY_KEY.key, "+"), FINDER_ONLY_KEY.page).toEqual(["Alt+Meta+y"]);
});

test("keyTokens formats each step of a chord as plain strings with modifier and key glyphs", () => {
  expect(keyTokens("$mod+Alt+y")).toEqual([`${MOD_KEY_LABEL}+${ALT_KEY_LABEL}+y`]);
  expect(keyTokens("g g")).toEqual(["g", "g"]);
  expect(keyTokens("ArrowDown Escape")).toEqual(["↓", "Esc"]);
});

const FIXED_PRESS = /^(?:Shift\+)?(?:[0-9]|Enter|Escape|Tab|Space|Arrow(?:Down|Left|Right|Up))$/;

const ONE_LETTER = /^[^\s0-9]$/;

const EVENT_NAME = /^(?:e|event|\w*Event)$/;

const FIELD_OWN_LETTERS: readonly string[] = [
  `${join("features", "issue-page", "node-caret.ts")} a`,
  `${join("features", "issue-page", "node-caret.ts")} A`,
];

function changeableKey(text: string): boolean {
  return (
    text.trim() !== "" &&
    text
      .trim()
      .split(/\s+/)
      .some((press) => !FIXED_PRESS.test(press))
  );
}

function writtenTexts(node: ts.Expression | undefined): string[] {
  if (node === undefined) return [];
  if (ts.isStringLiteralLike(node)) return [node.text];
  if (ts.isParenthesizedExpression(node) || ts.isAsExpression(node) || ts.isJsxExpression(node)) {
    return writtenTexts(node.expression);
  }
  if (ts.isConditionalExpression(node)) {
    return [...writtenTexts(node.whenTrue), ...writtenTexts(node.whenFalse)];
  }
  return [];
}

function readsPressedKey(node: ts.Expression, source: ts.SourceFile): boolean {
  if (ts.isParenthesizedExpression(node)) return readsPressedKey(node.expression, source);
  if (ts.isPropertyAccessExpression(node)) {
    const owner = ts.isPropertyAccessExpression(node.expression)
      ? node.expression.name.text
      : node.expression.getText(source);
    return node.name.text === "key" && EVENT_NAME.test(owner);
  }
  return (
    ts.isCallExpression(node) &&
    node.arguments.some((argument) => ts.isIdentifier(argument) && EVENT_NAME.test(argument.text))
  );
}

function pressedKeyNames(source: ts.SourceFile): Set<string> {
  const names = new Set<string>();
  const visit = (node: ts.Node): void => {
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.initializer !== undefined &&
      readsPressedKey(node.initializer, source)
    ) {
      names.add(node.name.text);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return names;
}

function propertyNamed(
  object: ts.ObjectLiteralExpression,
  name: string
): ts.ObjectLiteralElementLike | undefined {
  return object.properties.find(
    (property) =>
      property.name !== undefined && ts.isIdentifier(property.name) && property.name.text === name
  );
}

function writtenKeys(property: ts.ObjectLiteralElementLike | undefined): string[] {
  if (property === undefined || !ts.isPropertyAssignment(property)) return [];
  const { initializer } = property;
  if (ts.isStringLiteralLike(initializer)) return [initializer.text];
  if (ts.isArrayLiteralExpression(initializer)) {
    return initializer.elements.filter(ts.isStringLiteralLike).map((element) => element.text);
  }
  return [];
}

test("Settings offers exactly the actions that bindings name, and no binding, key hint or test of the pressed key keeps a key a person could change outside them", () => {
  const settings = render(
    createElement(MemoryRouter, null, createElement(KeyboardShortcutsSection))
  );
  const offered = [...settings.container.querySelectorAll("[data-keymap-action]")].map(
    (row) => row.getAttribute("data-keymap-action") ?? ""
  );
  settings.unmount();
  expect(offered.length, "Settings drew no action").toBeGreaterThan(0);

  const root = join(import.meta.dir, "..");
  const named = new Set<string>();
  const ownKeys: string[] = [];
  const lettersOutside: string[] = [];
  const fieldLettersSeen = new Set<string>();
  let bindings = 0;
  for (const entry of readdirSync(root, { recursive: true })) {
    const file = String(entry);
    if (!/\.tsx?$/.test(file) || /\.test\.tsx?$/.test(file) || file.includes("__tests__")) {
      continue;
    }
    const source = ts.createSourceFile(
      file,
      readFileSync(join(root, file), "utf8"),
      ts.ScriptTarget.Latest,
      true,
      file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
    );
    const pressed = pressedKeyNames(source);
    const isPressedKey = (node: ts.Expression) =>
      ts.isIdentifier(node)
        ? pressed.has(node.text)
        : !ts.isCallExpression(node) && readsPressedKey(node, source);
    const lineOf = (node: ts.Node) =>
      source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
    const report = (node: ts.Node, kind: string, key: string) => {
      if (FIELD_OWN_LETTERS.includes(`${file} ${key}`)) fieldLettersSeen.add(`${file} ${key}`);
      else lettersOutside.push(`${file}:${lineOf(node)} ${kind} ${key}`);
    };
    const visit = (node: ts.Node): void => {
      const property =
        (ts.isPropertyAssignment(node) || ts.isJsxAttribute(node)) && ts.isIdentifier(node.name)
          ? node.name.text
          : undefined;
      if (property === "hotkey" || property === "hint") {
        const value = (node as ts.PropertyAssignment | ts.JsxAttribute).initializer;
        for (const key of writtenTexts(value as ts.Expression | undefined)) {
          if (changeableKey(key)) report(node, property, key);
        }
      }
      if (
        ts.isBinaryExpression(node) &&
        (node.operatorToken.kind === ts.SyntaxKind.EqualsEqualsEqualsToken ||
          node.operatorToken.kind === ts.SyntaxKind.ExclamationEqualsEqualsToken)
      ) {
        for (const [one, two] of [
          [node.left, node.right],
          [node.right, node.left],
        ] as const) {
          if (ts.isStringLiteralLike(two) && ONE_LETTER.test(two.text) && isPressedKey(one)) {
            report(node, "pressed key", two.text);
          }
        }
      }
      if (
        ts.isCaseClause(node) &&
        ts.isStringLiteralLike(node.expression) &&
        ONE_LETTER.test(node.expression.text) &&
        isPressedKey(node.parent.parent.expression)
      ) {
        report(node, "pressed key", node.expression.text);
      }
      if (
        ts.isPropertyAssignment(node) &&
        ts.isIdentifier(node.name) &&
        node.name.text === "action"
      ) {
        const written = ts.isAsExpression(node.initializer)
          ? node.initializer.expression
          : node.initializer;
        if (ts.isStringLiteralLike(written) && /^[a-z-]+\.[a-z0-9-]+$/.test(written.text)) {
          named.add(written.text);
        }
      }
      if (ts.isObjectLiteralExpression(node) && propertyNamed(node, "effect") !== undefined) {
        bindings += 1;
        const changeable = writtenKeys(propertyNamed(node, "keys")).filter(changeableKey);
        if (changeable.length > 0) {
          ownKeys.push(`${file}:${lineOf(node)} ${changeable.join(", ")}`);
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
  }
  expect(bindings, "the scan found no binding").toBeGreaterThan(0);
  expect(
    offered.filter((action) => !named.has(action)),
    "actions Settings offers that no binding names"
  ).toEqual([]);
  expect(
    [...named].filter((action) => !offered.includes(action)),
    "actions bindings name that Settings does not offer"
  ).toEqual([]);
  expect(ownKeys, "bindings with a key a person could change that name no action").toEqual([]);
  expect(
    [...fieldLettersSeen].sort(),
    "the scan sees a text field's own letters, read from the pressed key"
  ).toEqual([...FIELD_OWN_LETTERS].sort());
  expect(
    lettersOutside,
    "a key a person could change, written in a hotkey, a hint or a test of the pressed key"
  ).toEqual([]);
});
