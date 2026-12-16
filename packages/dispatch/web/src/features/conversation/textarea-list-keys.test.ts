/**
 * The box's own list keys as a textarea takes them: one native command for each key that changes
 * the text, the caret it leaves where the editor's caret stands, the moves of a selection refused
 * whole past maxLength, and the input, keys and states it leaves to the browser or the host.
 */

import { expect, test } from "bun:test";

import {
  COMMAND_ENGINES,
  expectMarked,
  markedBox,
  standInExecCommand,
} from "./textarea-list-fixture";
import { listenListTyping, textareaListKey, textareaListNewline } from "./textarea-list-keys";
import { listSelectionTabEdit } from "./textarea-list-tab";

// Native insertText can cut a replacement at maxLength, so the moves of a selection that would
// pass it are refused whole: the key is taken and the text stays, though moving the first item
// alone would fit.
test("a selection's moves past maxLength are refused whole", () => {
  const text = "- One\n- Two\n- Three";
  const [from, to] = [text.indexOf("Two"), text.length];
  const edit = listSelectionTabEdit(text, from, to, false);
  expect(edit === undefined ? 0 : edit.replacement.length - (edit.end - edit.start)).toBe(4);
  const field = document.createElement("textarea");
  field.value = text;
  field.maxLength = text.length + 2;
  field.setSelectionRange(from, to);
  const event = new KeyboardEvent("keydown", { cancelable: true, key: "Tab", keyCode: 9 });
  expect(textareaListKey(event, field)).toBe(true);
  expect(event.defaultPrevented).toBe(true);
  expect(field.value).toBe(text);
  expect([field.selectionStart, field.selectionEnd]).toEqual([from, to]);
});

for (const state of ["readOnly", "disabled", "held", "composing", "keyCode229"] as const) {
  test(`leaves ${state} input alone`, () => {
    const field = document.createElement("textarea");
    field.value = "- Before\n- Target";
    field.setSelectionRange(field.value.length, field.value.length);
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
    }
    const event = new KeyboardEvent("keydown", {
      cancelable: true,
      isComposing: state === "composing",
      key: "Tab",
      keyCode: state === "keyCode229" ? 229 : 9,
    });
    expect(textareaListKey(event, field)).toBe(false);
    expect(event.defaultPrevented).toBe(false);
    expect(field.value).toBe("- Before\n- Target");
  });
}

// The box makes a key's edit with one native insertText, so one undo takes it back; a key taken
// with no change makes no command, so it adds no undo step. Where the key moves an item, a caret,
// or an end of a selection, that stood before an item's words on their line ends where the
// editor's caret stands: at the start of the words, past the opening delimiters of a mark they
// open with. Where the key moves nothing, as on a list's first item, every caret and end stays
// where it was. Any other caret or end stays where the person put it, moved only by the indent the
// key adds or takes away, at the start of the words before a mark's delimiters, inside an autolink
// or a picture alike. The newline key at those places still puts its caret where the editor's
// stands: past the opening delimiters of the new item's words, before an autolink the split leaves
// whole, and at the start of the new item's words. A caret on a later line of an item's words, in
// them or in the line's indent, stays where the person put it after Tab and Shift+Tab, which move
// that item or are taken with no change, and the newline key, which splits the item there, ends it
// at the start of the new item's words. At an empty item's bare marker, the space the key writes
// after it where it moves the item is part of the same command. `|` marks the caret, or the
// selection's ends, before and after the key.
for (const [key, before, after, made] of [
  ["Tab", "- Alpha\n|- Bravo", "- Alpha\n  - |Bravo", 1],
  ["Tab", "|- Alpha\n- Bravo", "|- Alpha\n- Bravo", 0],
  ["Tab", "|- **Bravo**", "|- **Bravo**", 0],
  [
    "Tab",
    "- a ![a|lt](https://example.com/a.png) c",
    "- a ![a|lt](https://example.com/a.png) c",
    0,
  ],
  ["Tab", "|- **Bold text** Alpha", "|- **Bold text** Alpha", 0],
  ["Tab", "- |**Bold text** Alpha", "- |**Bold text** Alpha", 0],
  ["Tab", "- Alpha\n- |**Bravo**", "- Alpha\n  - |**Bravo**", 1],
  ["Shift+Tab", "- Alpha\n  - |**Bravo**", "- Alpha\n- |**Bravo**", 1],
  ["Enter", "- Alpha\n- |**Bravo**", "- Alpha\n- \n- **|Bravo**", 1],
  ["Tab", "- Alpha\n- a <ht|tps://example.com>", "- Alpha\n  - a <ht|tps://example.com>", 1],
  ["Shift+Tab", "- Alpha\n  - a <ht|tps://example.com>", "- Alpha\n- a <ht|tps://example.com>", 1],
  ["Enter", "- Alpha\n- a <ht|tps://example.com>", "- Alpha\n- a \n- |<https://example.com>", 1],
  ["Tab", "1. Alpha\n2|. Bravo", "1. Alpha\n   1. |Bravo", 1],
  ["Shift+Tab", "1. Alpha\n   1|. Bravo", "1. Alpha\n2. |Bravo", 1],
  ["Enter", "1. Alpha\n2|. Bravo", "1. Alpha\n2. \n3. |Bravo", 1],
  ["Tab", "- One\n-| Tw|o\n- Three", "- One\n  - |Tw|o\n- Three", 1],
  [
    "Shift+Tab",
    "- [ ] One\n  - [| ] Two\n  - [ ] Th|ree",
    "- [ ] One\n- [ ] |Two\n- [ ] Th|ree",
    1,
  ],
  ["Tab", "- |One\n-| Two", "- |One\n-| Two", 0],
  ["Tab", "- Zero\n- Alpha\n  mo|re", "- Zero\n  - Alpha\n    mo|re", 1],
  ["Shift+Tab", "- Zero\n  - Alpha\nmo|re", "- Zero\n- Alpha\nmo|re", 1],
  ["Tab", "- Alpha\n | more", "- Alpha\n | more", 0],
  ["Enter", "- Zero\n- Alpha\n | more", "- Zero\n- Alpha\n- |more", 1],
  ["Tab", "* Alpha\n|  *\n* Charlie", "* Alpha\n|  *\n* Charlie", 0],
  ["Shift+Tab", "* Alpha\n|  *\n* Charlie", "* Alpha\n* |\n* Charlie", 1],
] as const) {
  test(`${key} puts the caret where the editor's caret stands: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { commands, restore } = standInExecCommand(field);
    try {
      const event = new KeyboardEvent("keydown", {
        cancelable: true,
        key: key === "Enter" ? "Enter" : "Tab",
        shiftKey: key === "Shift+Tab",
      });
      const taken =
        key === "Enter"
          ? textareaListNewline(event, field, "Enter")
          : textareaListKey(event, field);
      expect(taken).toBe(true);
      expect(event.defaultPrevented).toBe(true);
      expect(commands).toHaveLength(made);
      expectMarked(field, after);
    } finally {
      restore();
    }
  });
}

test("one native newline command leaves the caret after the new marker when later lines move", () => {
  const field = document.createElement("textarea");
  field.value = "9. Nine\n   1. Child";
  field.setSelectionRange(7, 7);
  const { commands, restore } = standInExecCommand(field);
  try {
    const event = new KeyboardEvent("keydown", { cancelable: true, key: "Enter", keyCode: 13 });
    expect(textareaListNewline(event, field, "Enter")).toBe(true);
    expect(event.defaultPrevented).toBe(true);
    expect(commands).toHaveLength(1);
    expect(field.value).toBe("9. Nine\n10. \n    1. Child");
    expect([field.selectionStart, field.selectionEnd]).toEqual([12, 12]);
  } finally {
    restore();
  }
});

for (const [value, at, after, caret] of [
  ["- Alpha\n- Bravo", 12, "- Alpha\n- Br\n- avo", 15],
  ["- Bravo", 0, "- \n- Bravo", 5],
  ["- Alpha\n  - - Bravo", 14, "- Alpha\n\n  - - \n    - Bravo", 22],
  ["- Parent\n  - ", 13, "- Parent\n- ", 11],
] as const) {
  test(`one native newline command leaves the specified value and caret: ${JSON.stringify(value)} at ${at}`, () => {
    const field = document.createElement("textarea");
    field.value = value;
    field.setSelectionRange(at, at);
    const { commands, restore } = standInExecCommand(field);
    try {
      const event = new KeyboardEvent("keydown", { cancelable: true, key: "Enter", keyCode: 13 });
      expect(textareaListNewline(event, field, "Enter")).toBe(true);
      expect(event.defaultPrevented).toBe(true);
      expect(commands).toHaveLength(1);
      expect(field.value).toBe(after);
      expect([field.selectionStart, field.selectionEnd]).toEqual([caret, caret]);
    } finally {
      restore();
    }
  });
}

// The newline key's command is the box's own edit, never typing for list typing to take in its
// place, whichever events the engine fires for it: at the start of a line of two markers, where
// list typing has an edit for the command's words were they typed (`listTypingEdit`), the key
// still makes its one insertText, though WebKit fires a `beforeinput` for it. `|` marks the caret
// before and after the key.
for (const engine of COMMAND_ENGINES) {
  test(`the newline key's command is no typing at a line of two markers in ${engine}`, () => {
    const field = markedBox("- |- Bravo");
    const stopListTyping = listenListTyping(field);
    const { commands, restore } = standInExecCommand(field, engine);
    try {
      const event = new KeyboardEvent("keydown", { cancelable: true, key: "Enter", keyCode: 13 });
      expect(textareaListNewline(event, field, "Enter")).toBe(true);
      expect(commands).toEqual([["insertText", "\n- "]]);
      expectMarked(field, "- \n- |- Bravo");
    } finally {
      restore();
      stopListTyping();
    }
  });
}

// The newline key leaves a box that takes no typing alone, as it does an input method's Enter,
// an Enter a host's own key took, and an Enter over a selection. Ctrl/Cmd+Enter and Alt+Enter
// stay the host's. Only the box's own newline key continues a list: Shift+Enter keeps its plain
// line where the newline key is Enter, and Enter keeps the host's send where Shift+Enter is.
for (const state of [
  "readOnly",
  "disabled",
  "held",
  "composing",
  "keyCode229",
  "prevented",
  "selection",
  "ctrlKey",
  "metaKey",
  "altKey",
  "Shift+Enter where Enter adds a line",
  "Enter where Enter sends",
] as const) {
  test(`the newline key leaves ${state} input alone`, () => {
    const field = document.createElement("textarea");
    field.value = "- Before\n- Target";
    field.setSelectionRange(state === "selection" ? 11 : 17, 17);
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
    }
    const event = new KeyboardEvent("keydown", {
      altKey: state === "altKey",
      cancelable: true,
      ctrlKey: state === "ctrlKey",
      isComposing: state === "composing",
      key: "Enter",
      keyCode: state === "keyCode229" ? 229 : 13,
      metaKey: state === "metaKey",
      shiftKey: state === "Shift+Enter where Enter adds a line",
    });
    if (state === "prevented") event.preventDefault();
    const newlineKey = state === "Enter where Enter sends" ? "Shift+Enter" : "Enter";
    expect(textareaListNewline(event, field, newlineKey)).toBe(false);
    expect(event.defaultPrevented).toBe(state === "prevented");
    expect(field.value).toBe("- Before\n- Target");
    expect([field.selectionStart, field.selectionEnd]).toEqual([
      state === "selection" ? 11 : 17,
      17,
    ]);
  });
}
