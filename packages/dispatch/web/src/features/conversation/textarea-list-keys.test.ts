/**
 * The box's newline key as a textarea takes it (`textareaListNewline`): one native command for
 * each key, so one undo step, an edit past maxLength left to the browser, and the keys, input and
 * states it leaves to the browser or the host. The lines the key writes are
 * `list-line-keys.test.ts`'s.
 */

import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { createElement } from "react";

import { box, ListDraft, withInsertText } from "./textarea-history-fixture";
import { type NewlineKey, textareaListNewline } from "./textarea-list-keys";

const UNDO = "{Control>}z{/Control}";
const REDO = "{Control>}{Shift>}z{/Shift}{/Control}";

/** Where `marked` puts the box's selection: the caret at its `|`, or the text between its two. */
function markedSelection(marked: string): readonly [number, number] {
  const start = marked.indexOf("|");
  const end = marked.indexOf("|", start + 1);
  return [start, end === -1 ? start : end - 1];
}

/** `field`'s text with `|` at each end of its selection, as the rows mark it. */
function marked(field: HTMLTextAreaElement): string {
  const { selectionEnd, selectionStart, value } = field;
  const ends = selectionStart === selectionEnd ? [selectionStart] : [selectionStart, selectionEnd];
  return ends.reduceRight((text, at) => `${text.slice(0, at)}|${text.slice(at)}`, value);
}

/** A box holding `marked` without its `|` marks, with the selection they put, alone in the
 *  document: a native edit edits only a box in the document (`replaceNatively`). */
function markedBox(marked: string): HTMLTextAreaElement {
  const field = document.createElement("textarea");
  document.body.replaceChildren(field);
  field.value = marked.replaceAll("|", "");
  field.setSelectionRange(...markedSelection(marked));
  return field;
}

/** Runs `row` with a stand-in for `document.execCommand("insertText")`, which happy-dom lacks,
 *  that replaces `field`'s selection and puts the caret after its text, and records each command
 *  it is given. */
function withCommands(
  field: HTMLTextAreaElement,
  row: (commands: readonly (readonly [string, string])[]) => void
): void {
  const commands: (readonly [string, string])[] = [];
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: (command: string, _ui: boolean, text = "") => {
      commands.push([command, text]);
      const { selectionEnd, selectionStart, value } = field;
      field.value = value.slice(0, selectionStart) + text + value.slice(selectionEnd);
      field.setSelectionRange(selectionStart + text.length, selectionStart + text.length);
      return true;
    },
  });
  try {
    row(commands);
  } finally {
    Reflect.deleteProperty(document, "execCommand");
  }
}

/** A press of `newlineKey`: Enter, or Shift+Enter. */
function newlinePress(newlineKey: NewlineKey): KeyboardEvent {
  return new KeyboardEvent("keydown", {
    cancelable: true,
    key: "Enter",
    keyCode: 13,
    shiftKey: newlineKey === "Shift+Enter",
  });
}

// The box's own newline key, Enter where Enter adds a line and Shift+Enter where Enter sends,
// writes its edit with one native insertText, so one undo takes it back. `|` marks the caret
// before and after the key.
for (const newlineKey of ["Enter", "Shift+Enter"] as const) {
  for (const [before, after] of [
    ["- Alpha|", "- Alpha\n- |"],
    ["- Al|pha", "- Al\n- |pha"],
    ["1. Alpha|", "1. Alpha\n2. |"],
    ["- [x] Done|", "- [x] Done\n- [ ] |"],
    ["- |", "\n|"],
    ["> - |", "> \n> |"],
  ] as const) {
    test(`${newlineKey}, the box's newline key, makes one native command: ${JSON.stringify(before)}`, () => {
      const field = markedBox(before);
      withCommands(field, (commands) => {
        const event = newlinePress(newlineKey);
        expect(textareaListNewline(event, field, newlineKey)).toBe(true);
        expect(event.defaultPrevented).toBe(true);
        expect(commands).toHaveLength(1);
        expect(marked(field)).toBe(after);
      });
    });
  }
}

/** A comment's box, whose newline key is Enter, holding `before` without its `|` marks, with the
 *  selection they put, focused, with the page given the browser's `insertText` command. */
async function withListBox(
  before: string,
  row: (field: HTMLTextAreaElement, user: UserEvent) => Promise<void>
): Promise<void> {
  await withInsertText(async () => {
    const user = userEvent.setup();
    render(createElement(ListDraft, { initial: before.replaceAll("|", "") }));
    const field = box();
    await user.click(field);
    field.setSelectionRange(...markedSelection(before));
    await row(field, user);
  });
}

// One Undo of the newline key puts back the text and the caret from before the key, and Redo
// puts back the caret the key left.
for (const [before, after] of [
  ["- Alpha Br|avo", "- Alpha Br\n- |avo"],
  ["- Alpha\n- |", "- Alpha\n\n|"],
] as const) {
  test(`one Undo of the newline key puts back its caret, and Redo the key's: ${JSON.stringify(before)}`, async () => {
    await withListBox(before, async (field, user) => {
      await user.keyboard("{Enter}");
      expect(marked(field)).toBe(after);
      await user.keyboard(UNDO);
      expect(marked(field)).toBe(before);
      await user.keyboard(REDO);
      expect(marked(field)).toBe(after);
    });
  });
}

test("each Undo of two newline keys puts back the caret before its own key", async () => {
  await withListBox("- One|", async (field, user) => {
    await user.keyboard("{Enter}{Enter}");
    expect(marked(field)).toBe("- One\n\n|");
    await user.keyboard(UNDO);
    expect(marked(field)).toBe("- One\n- |");
    await user.keyboard(UNDO);
    expect(marked(field)).toBe("- One|");
  });
});

test("Undo of words typed after the newline key leaves the key's edit, and the next Undo takes back the key", async () => {
  await withListBox("- One|", async (field, user) => {
    await user.keyboard("{Enter}x");
    expect(marked(field)).toBe("- One\n- x|");
    await user.keyboard(UNDO);
    expect(marked(field)).toBe("- One\n- |");
    await user.keyboard(UNDO);
    expect(marked(field)).toBe("- One|");
  });
});

// The native edit lifts the box's maxLength while it runs, so the key refuses an edit that would
// pass it whole and leaves the press to the browser, whose own newline adds what still fits.
for (const [room, taken] of [
  [2, false],
  [3, true],
] as const) {
  test(`the newline key ${taken ? "takes" : "leaves to the browser"} an edit with ${room} characters of room under maxLength for its 3`, () => {
    const field = markedBox("- Alpha|");
    field.maxLength = "- Alpha".length + room;
    withCommands(field, (commands) => {
      const event = newlinePress("Enter");
      expect(textareaListNewline(event, field, "Enter")).toBe(taken);
      expect(event.defaultPrevented).toBe(taken);
      expect(commands).toHaveLength(taken ? 1 : 0);
      expect(marked(field)).toBe(taken ? "- Alpha\n- |" : "- Alpha|");
    });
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
    const field = markedBox(state === "selection" ? "- Before\n- T|arget|" : "- Before\n- Target|");
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
      document.body.replaceChildren(group);
    }
    withCommands(field, (commands) => {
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
      expect(commands).toEqual([]);
      expect(marked(field)).toBe(
        state === "selection" ? "- Before\n- T|arget|" : "- Before\n- Target|"
      );
    });
  });
}
