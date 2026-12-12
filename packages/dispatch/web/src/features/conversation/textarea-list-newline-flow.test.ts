import { expect, test } from "bun:test";
import {
  blockWords,
  firstItem,
  gfmItems,
  gfmTree,
  itemWords,
} from "../../__tests__/markdown-list-items";
import { listNewlineEdit } from "./textarea-list-newline";

function newline(text: string, caret: number) {
  const edit = listNewlineEdit(text, caret);
  if (edit === undefined) throw new Error("The list newline key was not taken");
  return {
    text: text.slice(0, edit.start) + edit.text + text.slice(edit.end),
    caret: edit.caret,
  };
}

// Construct the empty task with the newline key after a task's words, as the live editor does.
// A second newline and the words typed next must not join two paragraph words into `Zedmore`.
for (const [before, expected] of [
  [
    "- [x] Alpha\n\n  more",
    [
      ["Alpha", null, 1, true],
      ["[ ]", null, 1, null],
      ["Zed", null, 1, false],
    ],
  ],
  [
    "- [ ] Zero\n  - [x] Alpha\n\n    more\n- [x] Bravo",
    [
      ["Zero", null, 1, false],
      ["Alpha", "Zero", 2, true],
      ["[ ]", "Zero", 2, null],
      ["Zed", "Zero", 2, false],
      ["Bravo", null, 1, true],
    ],
  ],
] as const) {
  test(`an editor-created empty task keeps typed words apart from its later paragraph: ${JSON.stringify(before)}`, () => {
    const first = newline(before, before.indexOf("Alpha") + "Alpha".length);
    const second = newline(first.text, first.caret);
    const typed = second.text.slice(0, second.caret) + "Zed" + second.text.slice(second.caret);
    expect(gfmItems(typed)).toEqual(expected);
    expect(blockWords(firstItem(gfmTree(typed), (item) => itemWords(item) === "Zed"))).toEqual([
      "Zed",
      "more",
    ]);
  });
}

// The first newline key after the words makes that empty task: the box stands alone on its marker
// line, a blank line follows, then the later content, with the caret after the box. `Zed` typed
// there is the task's words, and `more` stays a paragraph of its own, as the editor stores it.
for (const [before, expected] of [
  [
    "- [x] Alpha\n\n  more",
    [
      ["Alpha", null, 1, true],
      ["Zed", null, 1, false],
    ],
  ],
  [
    "- [ ] Zero\n  - [x] Alpha\n\n    more\n- [x] Bravo",
    [
      ["Zero", null, 1, false],
      ["Alpha", "Zero", 2, true],
      ["Zed", "Zero", 2, false],
      ["Bravo", null, 1, true],
    ],
  ],
] as const) {
  test(`the newline key after a task's words keeps the new task's box apart from its later paragraph: ${JSON.stringify(before)}`, () => {
    const first = newline(before, before.indexOf("Alpha") + "Alpha".length);
    const typed = first.text.slice(0, first.caret) + "Zed" + first.text.slice(first.caret);
    expect(gfmItems(typed)).toEqual(expected);
    expect(blockWords(firstItem(gfmTree(typed), (item) => itemWords(item) === "Zed"))).toEqual([
      "Zed",
      "more",
    ]);
  });
}
