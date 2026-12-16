import { expect, test } from "bun:test";

import { expectMarked, markedBox, standInExecCommand } from "./textarea-list-fixture";
import { listenListTyping, textareaListKey, textareaListNewline } from "./textarea-list-keys";

/** The engine's own Undo or Redo of a native edit: `text` back in the box, with the selection the
 *  engine leaves, here the whole text, as no engine leaves the person's selection, then the
 *  history input. */
function history(
  field: HTMLTextAreaElement,
  inputType: "historyRedo" | "historyUndo",
  text: string
) {
  field.value = text;
  field.setSelectionRange(0, text.length);
  field.dispatchEvent(new InputEvent("input", { inputType }));
}

/** A press of `key` on `field`, through the list key that takes it. */
function press(field: HTMLTextAreaElement, key: "Enter" | "Shift+Tab" | "Tab"): void {
  const event = new KeyboardEvent("keydown", {
    cancelable: true,
    key: key === "Enter" ? "Enter" : "Tab",
    shiftKey: key === "Shift+Tab",
  });
  const taken =
    key === "Enter" ? textareaListNewline(event, field, "Enter") : textareaListKey(event, field);
  expect(taken).toBe(true);
}

/** Puts list typing and the stand-in command on `field` for `check`, and takes both off after it. */
function withBox(marked: string, check: (field: HTMLTextAreaElement) => void): void {
  const field = markedBox(marked);
  const stopListTyping = listenListTyping(field);
  const { restore } = standInExecCommand(field);
  try {
    check(field);
  } finally {
    restore();
    stopListTyping();
  }
}

// One Undo of a list key puts back the text and the selection from before the key, as the
// document editor's Undo puts back its selection, and Redo puts back the selection the key left.
// `|` marks the selection before the key, and after it.
for (const [key, before, after] of [
  ["Tab", "- One\n- Two\n- Thr|ee", "- One\n- Two\n  - Thr|ee"],
  ["Shift+Tab", "- One\n  - T|wo\n  - Thr|ee", "- One\n- T|wo\n- Thr|ee"],
  ["Enter", "- Alpha Br|avo", "- Alpha Br\n- |avo"],
] as const) {
  test(`one Undo of ${key} puts back its selection, and Redo the key's: ${JSON.stringify(before)}`, () => {
    withBox(before, (field) => {
      press(field, key);
      expectMarked(field, after);
      history(field, "historyUndo", before.replaceAll("|", ""));
      expectMarked(field, before);
      history(field, "historyRedo", after.replaceAll("|", ""));
      expectMarked(field, after);
    });
  });
}

test("Undo of Tab over a selection made backward puts back its direction", () => {
  withBox("- One\n  - T|wo\n  - Thr|ee", (field) => {
    field.setSelectionRange(field.selectionStart, field.selectionEnd, "backward");
    press(field, "Shift+Tab");
    history(field, "historyUndo", "- One\n  - Two\n  - Three");
    expectMarked(field, "- One\n  - T|wo\n  - Thr|ee");
    expect(field.selectionDirection).toBe("backward");
  });
});

// Two list keys, then two Undos: each Undo puts back the text and selection before its own key.
test("each Undo of two list keys puts back the selection before its own key", () => {
  withBox("- One|", (field) => {
    press(field, "Enter");
    press(field, "Tab");
    expectMarked(field, "- One\n  - |");
    history(field, "historyUndo", "- One\n- ");
    expectMarked(field, "- One\n- |");
    history(field, "historyUndo", "- One");
    expectMarked(field, "- One|");
  });
});

// The person's own typing after a list key is the engine's step: its Undo keeps the engine's
// selection, and the next Undo, of the key, puts back the selection from before the key.
test("Undo of words typed after a list key keeps the engine's selection", () => {
  withBox("- One\n- Tw|o", (field) => {
    press(field, "Tab");
    field.setRangeText("x", field.selectionStart, field.selectionEnd, "end");
    field.dispatchEvent(new InputEvent("input", { data: "x", inputType: "insertText" }));
    history(field, "historyUndo", "- One\n  - Two");
    expect([field.selectionStart, field.selectionEnd]).toEqual([0, field.value.length]);
    history(field, "historyUndo", "- One\n- Two");
    expectMarked(field, "- One\n- Tw|o");
  });
});
