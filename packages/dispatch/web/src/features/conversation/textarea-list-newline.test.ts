import { expect, test } from "bun:test";

import { markdownItems } from "../../__tests__/markdown-list-items";
import { listNewlineEdit, textareaListNewline } from "./textarea-list-tab";
import { applyListKey, itemDepth } from "./textarea-list-tab-fixture";

/** The text after the newline key with the caret at `caret`, or undefined where the key is the
 *  browser's own newline. */
function applyNewline(text: string, caret = text.length): string | undefined {
  const edit = listNewlineEdit(text, caret);
  if (edit === undefined) return undefined;
  return text.slice(0, edit.start) + edit.text + text.slice(edit.end);
}

// The newline key at the end of a list item's line starts the next item of the same list, with
// the same indent and kind of marker: a number counts on, and a task, checked or not, is followed
// by an empty box. An item's later lines stay where they were, after the new item.
for (const [before, caret, after] of [
  ["- One", 5, "- One\n- "],
  ["* One", 5, "* One\n* "],
  ["+ One", 5, "+ One\n+ "],
  ["-   One", 7, "-   One\n-   "],
  ["1. One", 6, "1. One\n2. "],
  ["9. Nine", 7, "9. Nine\n10. "],
  ["1) One", 6, "1) One\n2) "],
  ["- [ ] One", 9, "- [ ] One\n- [ ] "],
  ["- [x] Done", 10, "- [x] Done\n- [ ] "],
  ["1. [X] Ship", 11, "1. [X] Ship\n2. [ ] "],
  ["- One\n  - Two", 13, "- One\n  - Two\n  - "],
  ["1. One\n   1. Two", 16, "1. One\n   1. Two\n   2. "],
  ["> - One", 7, "> - One\n> - "],
  ["- One\n- Two", 5, "- One\n- \n- Two"],
] as const) {
  test(`the newline key continues the list: ${JSON.stringify(before)} at ${caret}`, () => {
    expect(applyNewline(before, caret)).toBe(after);
  });
}

// On an empty item the newline key ends the list: the item's marker goes, a task's box with it,
// and no line is added. A quote stays around the line. A new empty item that Tab nested under its
// parent's words is a list item too, though CommonMark reads it as more of those words.
for (const [before, after] of [
  ["- ", ""],
  ["1. ", ""],
  ["- [x] ", ""],
  ["- One\n- ", "- One\n"],
  ["1. One\n2. ", "1. One\n"],
  ["- [ ] One\n- [ ] ", "- [ ] One\n"],
  ["- One\n  - Two\n  - ", "- One\n  - Two\n"],
  ["> - One\n> - ", "> - One\n> "],
  ["- One\n  - ", "- One\n"],
  ["1. One\n   1. ", "1. One\n"],
  ["- One\n  -", "- One\n"],
  ["> - One\n>   - ", "> - One\n> "],
] as const) {
  test(`the newline key on an empty item ends the list: ${JSON.stringify(before)}`, () => {
    const ended = applyNewline(before);
    expect(ended).toBe(after);
    expect(ended?.split("\n").length).toBe(before.split("\n").length);
  });
}

// Away from the end of a list item's own line the newline key is the browser's: in plain text, in
// code, in an item's words, on an item's later line, on a number that cannot start a list inside
// a paragraph, and on a bare marker under a paragraph.
for (const [text, caret] of [
  ["Plain text", 10],
  ["# Heading", 9],
  ["- One", 3],
  ["```md\n- One", 11],
  ["    - One", 9],
  ["- One\n  more", 12],
  ["Before\n2. Two", 13],
  ["Before\n- ", 9],
] as const) {
  test(`the newline key stays native: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(listNewlineEdit(text, caret)).toBeUndefined();
  });
}

// CommonMark reads at most nine digits as a list number, so the item after 999999999 gets no
// marker: the newline key adds the browser's plain new line, and the list keeps its one item.
// The largest nine-digit number is still reached by counting on.
test("after item 999999999 the newline key adds a plain line and no marker", () => {
  const text = "999999999. One";
  expect(listNewlineEdit(text, text.length)).toBeUndefined();
  const native = `${text}\n`;
  expect(markdownItems(native).map(([words]) => words)).toEqual(["One"]);
  expect(applyNewline("99999999. Eight")).toBe("99999999. Eight\n100000000. ");
});

// A list written with the newline key and Tab alone: the key continues each list, Tab nests the
// new item, the key continues the sublist, and the key on its empty item ends the list. CommonMark
// reads the second and third items under the first.
for (const [first, nested, next] of [
  ["- One", "- One\n  - Two\n  - Three", "  - "],
  ["1. One", "1. One\n   1. Two\n   2. Three", "   3. "],
  ["- [ ] One", "- [ ] One\n  - [ ] Two\n  - [ ] Three", "  - [ ] "],
] as const) {
  test(`the newline key and Tab write a nested list: ${JSON.stringify(first)}`, () => {
    let text = `${applyNewline(first)}Two`;
    text = applyListKey(text, text.length, false) ?? "";
    text = `${applyNewline(text)}Three`;
    expect(text).toBe(nested);
    expect(itemDepth(text, "One")).toBe(1);
    expect(itemDepth(text, "Two")).toBe(2);
    expect(itemDepth(text, "Three")).toBe(2);
    const continued = applyNewline(text);
    expect(continued).toBe(`${nested}\n${next}`);
    expect(applyNewline(continued ?? "")).toBe(`${nested}\n`);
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
