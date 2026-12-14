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

// An item's words end in a line that a blank line before it would make code or take out of the
// item, and under them stands a lone marker line, which the box reads as an empty item of the
// item and Dispatch's readers as a heading's underline or words. At the end of the item's marker
// line, the key splits the paragraph there: the new item holds the continuation line, escaped so
// that it stays words, and the marker line stays under it.
for (const [before, caret, after, afterCaret] of [
  ["  + a\n  b\n\n* a\n      -\n    -", 14, "  + a\n  b\n\n* a\n* \n  \\-\n    -", 17],
  [
    "*\n- [ ]\n- a\n      1)\n b\n   - \n -\t\n      - a",
    11,
    "*\n- [ ]\n- a\n- \n  1\\)\n b\n   - \n -\t\n      - a",
    14,
  ],
  [
    " \n+ a\n      1. -\n  -\n        a\n *\n  - 1.\n a",
    5,
    " \n+ a\n+ \n  1\\. -\n  -\n        a\n *\n  - 1.\n a",
    8,
  ],
  [
    ">   1.\n> a\n  > - a\n    - -\n>   -\n> 1.\n  > - a\n    [ ]\n>   -\n> - -",
    18,
    ">   1.\n> a\n  > - a\n  > - \n  >   \\- -\n>   -\n> 1.\n  > - a\n    [ ]\n>   -\n> - -",
    25,
  ],
  [
    ">   [ ]\n> code\n  - -\n    > - a\n>   a\n> code\n  > - a\n    +\n>   -\n> -",
    51,
    ">   [ ]\n> code\n  - -\n    > - a\n>   a\n> code\n  > - a\n  > - \n  >   \\+\n>   -\n> -",
    58,
  ],
] as const) {
  test(`the newline key splits words that a lone marker line stands under: ${JSON.stringify(before)} at ${caret}`, () => {
    expect(newline(before, caret)).toEqual({ caret: afterCaret, text: after });
  });
}

// The empty item `   1)` stands right after lines the box reads as indented code, and Dispatch's
// readers read it as an item, as the box does: the newline key on the next item, `1. a`, splits it
// with both readings agreeing on the blocks before it.
const afterBoxCode = "   - a\n      - 1.\n    -\n       code\n   1)\n\t- 1.\n   1. a\n  # h";
for (const [caret, after, afterCaret] of [
  [51, "   - a\n      - 1.\n    -\n       code\n   1)\n\t- 1.\n   1. \n   2. a\n  # h", 61],
  [53, "   - a\n      - 1.\n    -\n       code\n   1)\n\t- 1.\n   1. \n   2. a\n  # h", 61],
  [54, "   - a\n      - 1.\n    -\n       code\n   1)\n\t- 1.\n   1. \n   2. a\n  # h", 61],
  [55, "   - a\n      - 1.\n    -\n       code\n   1)\n\t- 1.\n   1. a\n   2. \n  # h", 62],
] as const) {
  test(`the newline key splits an item after an empty item that follows the box's code: at ${caret}`, () => {
    expect(newline(afterBoxCode, caret)).toEqual({ caret: afterCaret, text: after });
  });
}
