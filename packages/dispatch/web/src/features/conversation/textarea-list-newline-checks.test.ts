/**
 * The newline key's one contract judges what each form reads as, not only its words: a hard break
 * that ends an item's words before a line of markers alone, the item that a lift leaves empty
 * after indented code, the marks, links, atoms, blanks and task state of a split item's words, the
 * kind, delimiter and start of each list, the lifted item's new marker, and the bytes of every
 * line the key does not write.
 */

import { expect, test } from "bun:test";

import { gfmTree, itemWords, type TaskNode } from "../../__tests__/markdown-list-items";
import type { SourceEdit } from "./textarea-list-edits";
import { applyNewlineEdit, pressedNewline } from "./textarea-list-fixture";
import type { NewlinePlan } from "./textarea-list-newline-contract";
import { checkedNewline } from "./textarea-list-newline-intent";

/** A node of the tree GFM reads, with a list's kind and start. */
interface ListNode extends TaskNode {
  readonly ordered?: boolean | null;
  readonly start?: number | null;
  readonly children?: readonly ListNode[];
}

/** A plan that splits the item whose marker starts at `item` inside or at the end of its words,
 *  which start at `words`, the new item's words starting at `cut`, with `edits`, and leaves the
 *  caret at `caret`. */
function wordsSplit(
  item: number,
  words: number,
  cut: number,
  edits: readonly SourceEdit[],
  caret: number,
  bare = false
): NewlinePlan {
  return {
    caret,
    edits,
    intent: { bare, box: false, cut, item, kind: "split", lead: 0, start: false, words },
  };
}

// Dispatch reads a backslash at the end of an item's words, before a line of markers alone that
// the box reads as an empty sub-item, as a hard break that joins that line to the words: the
// same reading before the key and after it. The key writes its form there, as it does after a
// break of two trailing spaces, and throws nothing.
for (const [text, carets, written] of [
  ["- a\\\n  1.", [0, 1, 2], { caret: 5, text: "- \n- a\\\n  1." }],
  ["- x\n- a\\\n  2)", [4, 5, 6], { caret: 9, text: "- x\n- \n- a\\\n  2)" }],
  ["> - a\\\n>   1.", [2, 4], { caret: 9, text: "> - \n> - a\\\n>   1." }],
  ["- w\\\n  * ", [0, 1, 2], { caret: 5, text: "- \n- w\\\n  * " }],
  ["- w\\\n  + ", [0, 1, 2], { caret: 5, text: "- \n- w\\\n  + " }],
  ["- w\\\n  1. ", [0, 1, 2], { caret: 5, text: "- \n- w\\\n  1. " }],
  ["- w\\\n\t* ", [0, 1, 2], { caret: 5, text: "- \n- w\\\n\t* " }],
  ["- [X] w\\\n    1)", [0, 1, 2, 3, 4, 5, 6], { caret: 13, text: "- [ ] \n- [X] w\\\n    1)" }],
  // The marker line that this split empties stands right under Alpha's words, where Dispatch
  // would read its `-` as Alpha's heading underline, so the key writes a blank line before it.
  [
    "- Alpha\n  - w\\\n    * ",
    [8, 9, 10, 11, 12],
    { caret: 18, text: "- Alpha\n\n  - \n  - w\\\n    * " },
  ],
  ["- w\\\n  * \n- x", [10, 11, 12], { caret: 15, text: "- w\\\n  * \n- \n- x" }],
  ["- w\\\n  * \n- x", [13], { caret: 16, text: "- w\\\n  * \n- x\n- " }],
] as const) {
  for (const caret of carets) {
    test(`the newline key splits an item whose words end in a backslash break above markers alone: ${JSON.stringify(text)} at ${caret}`, () => {
      expect(pressedNewline(text, caret)).toEqual(written);
    });
  }
}

// A split inside the words of the item above moves the item whose words end in the break into
// the new item with its line of markers alone, which Dispatch keeps in those words.
for (const [caret, written] of [
  [3, { caret: 6, text: "- A\n- lpha\n  - w\\\n    * " }],
  [4, { caret: 7, text: "- Al\n- pha\n  - w\\\n    * " }],
  [5, { caret: 8, text: "- Alp\n- ha\n  - w\\\n    * " }],
  [6, { caret: 9, text: "- Alph\n- a\n  - w\\\n    * " }],
  [7, { caret: 10, text: "- Alpha\n- \n  - w\\\n    * " }],
] as const) {
  test(`the newline key splits the item above one whose words end in a backslash break: at ${caret}`, () => {
    expect(pressedNewline("- Alpha\n  - w\\\n    * ", caret)).toEqual(written);
  });
}

// Lifting the inner task of `- * [ ]` leaves the outer item empty right after indented code, where
// Dispatch's readers still hold the code open and would read that item as words: the key changes
// nothing there, and the caret stays.
test("the newline key changes nothing where a lift leaves an item empty in open indented code", () => {
  const text = "    code\n\n- * [ ]";
  expect(pressedNewline(text, 13)).toEqual({ caret: 13, text });
});

// Taking the marker of the inner empty item off a line of list markers alone leaves that line the
// marker line of the outer item, which also holds the inner item's later siblings. The blank line
// that a removal puts after the emptied line ends that outer item before them, so they would leave
// it: the key changes nothing, wherever the caret stands after the inner marker.
for (const [text, carets] of [
  ["- a\n  - - \n    - b", [9, 10]],
  ["- Alpha\n  - - \n    - Bravo", [13, 14]],
  ["- - \n  - b", [3, 4]],
] as const) {
  for (const caret of carets) {
    test(`the newline key changes nothing on an inner empty item whose outer item holds its later siblings: ${JSON.stringify(text)} at ${caret}`, () => {
      expect(pressedNewline(text, caret)).toEqual({ caret, text });
    });
  }
}

test("the newline key changes nothing on such an inner empty item inside a quote", () => {
  const text = "> - - \n>   - b";
  expect(pressedNewline(text, 6)).toEqual({ caret: 6, text });
});

// Where a quote stands between the two markers, or the inner empty item is the last of its list, or
// no other marker stands on its line, the key keeps its forms.
for (const [text, caret, written] of [
  ["- > - \n  > - b", 6, { caret: 4, text: "- > \n  > - b" }],
  ["- a\n  - - ", 10, { caret: 13, text: "- a\n\n  -\n  - " }],
  ["- a\n  - - \n  - c", 10, { caret: 13, text: "- a\n\n  -\n  - \n  - c" }],
  [
    "1. Parent\n   1. Before\n   2. \n   3. Tail",
    29,
    { caret: 27, text: "1. Parent\n   1. Before\n\n   \n\n   3. Tail" },
  ],
] as const) {
  test(`the newline key keeps its form next to an inner empty item whose outer item holds its later siblings: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
  });
}

// Each plan below writes a result whose plain words the box reads as the split item's, but which
// reads otherwise: a list that starts at another number, a task where the words held a literal
// box, a mark or a link lost, a blank lost or an NBSP dropped away from the split. The contract
// writes none of them; the key's own plan for the same press passes.
for (const [name, text, caret, plan, own] of [
  [
    "a list that starts at 1 where it started at 3",
    "3. A\n4. B",
    3,
    {
      caret: 7,
      edits: [
        { end: 1, start: 0, text: "1" },
        { end: 3, start: 3, text: "\n2. " },
      ],
      intent: {
        bare: false,
        box: false,
        cut: 3,
        item: 0,
        kind: "split",
        lead: 0,
        start: true,
        words: 3,
      },
    },
    { caret: 7, text: "3. \n4. A\n4. B" },
  ],
  [
    "a task read in words that held a literal box",
    "- a [ ] b",
    4,
    wordsSplit(0, 2, 4, [{ end: 4, start: 4, text: "\n- " }], 7),
    { caret: 7, text: "- a \n- \\[ ] b" },
  ],
  [
    "strong words that lose their mark",
    "- **Bold text**",
    8,
    wordsSplit(0, 2, 8, [{ end: 15, start: 2, text: "Bold\n- text" }], 9),
    { caret: 13, text: "- **Bold**\n-  **text**" },
  ],
  [
    "linked words that lose their link",
    "- [one two](http://x.y)",
    7,
    wordsSplit(0, 2, 7, [{ end: 23, start: 6, text: "](http://x.y)\n- two" }], 22),
    { caret: 24, text: "- [one ](http://x.y)\n- [two](http://x.y)" },
  ],
  [
    "a blank lost inside the new item's words",
    "- foo bar baz",
    6,
    wordsSplit(
      0,
      2,
      6,
      [
        { end: 6, start: 6, text: "\n- " },
        { end: 10, start: 9, text: "" },
      ],
      9
    ),
    { caret: 9, text: "- foo \n- bar baz" },
  ],
  [
    "an NBSP dropped from the split item's words",
    "- one\u00a0two three",
    10,
    wordsSplit(
      0,
      2,
      10,
      [
        { end: 6, start: 5, text: "" },
        { end: 10, start: 10, text: "\n- " },
      ],
      12
    ),
    { caret: 13, text: "- one\u00a0two \n- three" },
  ],
] as const) {
  test(`the newline contract refuses a split that reads otherwise: ${name}`, () => {
    expect(() => checkedNewline(text, plan, caret)).toThrow();
    expect(pressedNewline(text, caret)).toEqual(own);
  });
}

// Each plan below keeps the words of the paragraph it splits across the two items, but cuts them
// elsewhere than its intent's cut, the place of the caret: a letter early or a word late, inside a
// mark, at the end of the words where the caret stood inside them, and a task's word late. The
// contract writes none of them; the key's own plan for the same press passes.
for (const [name, text, caret, plan, own] of [
  [
    "a letter before the caret",
    "- one two",
    5,
    wordsSplit(0, 2, 5, [{ end: 4, start: 4, text: "\n- " }], 7),
    { caret: 8, text: "- one\n-  two" },
  ],
  [
    "a word after the caret",
    "- one two three",
    6,
    wordsSplit(0, 2, 6, [{ end: 10, start: 9, text: "\n- " }], 12),
    { caret: 9, text: "- one \n- two three" },
  ],
  [
    "a letter before the caret inside a mark",
    "- **one two**",
    7,
    wordsSplit(0, 2, 7, [{ end: 6, start: 6, text: "**\n- **" }], 13),
    { caret: 12, text: "- **one**\n-  **two**" },
  ],
  [
    "the end of the words for a caret inside them",
    "- one two",
    5,
    wordsSplit(0, 2, 5, [{ end: 9, start: 9, text: "\n- " }], 12, true),
    { caret: 8, text: "- one\n-  two" },
  ],
  [
    "a task's word after the caret",
    "- [x] one two three",
    10,
    {
      caret: 20,
      edits: [{ end: 14, start: 13, text: "\n- [ ] " }],
      intent: {
        bare: false,
        box: true,
        cut: 10,
        item: 0,
        kind: "split",
        lead: 0,
        start: false,
        words: 2,
      },
    },
    { caret: 17, text: "- [x] one \n- [ ] two three" },
  ],
] as const) {
  test(`the newline contract refuses a split that cuts the words elsewhere: ${name}`, () => {
    expect(() => checkedNewline(text, plan, caret)).toThrow("words are not kept");
    expect(pressedNewline(text, caret)).toEqual(own);
  });
}

// A split that leaves an inline HTML tag alone on the split item's line keeps the tag as written:
// the box then reads that line as an HTML block, as the editor's own stored Markdown does. The
// block may hold that tag and nothing else.
test("the newline contract writes a split that leaves an inline HTML tag alone on its line", () => {
  const text = "- <b>tag</b> x";
  const plan = wordsSplit(0, 2, 5, [{ end: 5, start: 5, text: "\n- " }], 8);
  expect(applyNewlineEdit(text, checkedNewline(text, plan, 5))).toEqual({
    caret: 8,
    text: "- <b>\n- tag</b> x",
  });
});

for (const [name, caret, plan] of [
  ["another tag", 5, wordsSplit(0, 2, 5, [{ end: 5, start: 2, text: "<i>\n- " }], 8)],
  ["words beside the tag", 8, wordsSplit(0, 2, 8, [{ end: 8, start: 5, text: "\n  tag\n- " }], 15)],
] as const) {
  test(`the newline contract refuses an HTML block on the split item's line that holds ${name}`, () => {
    expect(() => checkedNewline("- <b>tag</b> x", plan, caret)).toThrow();
  });
}

// Every line outside the lines the key writes keeps its bytes, also inside an item that the key
// moves where no column of it moves, and outside the blank lines that a list's end puts around the
// emptied line. A later line of a block the key moves moves as far as that block's first line, no
// further. A backslash goes in only before what can open block syntax, and before a task's box
// only where it opens the first words of an item and GFM reads it as a box there. None of the
// plans below changes a reading: one rewrites a moved item's later line, one loosens a later list,
// two move a later line of the split item past its first block's move, one escapes a `[\t]` box
// that GFM reads as words either way, and two escape a box on a later paragraph or a lazy line.
for (const [name, text, caret, plan] of [
  [
    "a later line of a moved item rewritten",
    "- A\n  - k1\n    more\n  - k2",
    3,
    wordsSplit(
      0,
      2,
      3,
      [
        { end: 3, start: 3, text: "\n- " },
        { end: 15, start: 11, text: "" },
      ],
      6,
      true
    ),
  ],
  [
    "a blank line put in a later list",
    "- Alpha\n- \n- Bravo\n\n1. x\n2. y",
    10,
    {
      caret: 9,
      edits: [
        { end: 8, start: 8, text: "\n" },
        { end: 10, start: 8, text: "" },
        { end: 11, start: 11, text: "\n" },
        { end: 25, start: 25, text: "\n" },
      ],
      intent: { blankLines: [8, 11, 25], item: 8, kind: "remove" },
    },
  ],
  [
    "a backslash put in a line after the split item",
    "- a\n\npara\n!",
    3,
    wordsSplit(
      0,
      2,
      3,
      [
        { end: 3, start: 3, text: "\n- " },
        { end: 10, start: 10, text: "\\" },
      ],
      6,
      true
    ),
  ],
  [
    "a backslash put inside a moved item's later line",
    "- A\n  - k1\n    more!",
    3,
    wordsSplit(
      0,
      2,
      3,
      [
        { end: 3, start: 3, text: "\n- " },
        { end: 19, start: 19, text: "\\" },
      ],
      6,
      true
    ),
  ],
  [
    "a lazy line moved past the split item's first block",
    "9. Alpha\n   more",
    3,
    {
      caret: 8,
      edits: [
        { end: 3, start: 3, text: "\n10. " },
        { end: 12, start: 9, text: "       " },
      ],
      intent: {
        bare: false,
        box: false,
        cut: 3,
        item: 0,
        kind: "split",
        lead: 0,
        start: true,
        words: 3,
      },
    },
  ],
  [
    "a later paragraph moved past the split item's first block",
    "9. Alpha\n   more\n\n   para",
    3,
    {
      caret: 8,
      edits: [
        { end: 3, start: 3, text: "\n10. " },
        { end: 12, start: 9, text: "    " },
        { end: 21, start: 18, text: "       " },
      ],
      intent: {
        bare: false,
        box: false,
        cut: 3,
        item: 0,
        kind: "split",
        lead: 0,
        start: true,
        words: 3,
      },
    },
  ],
  [
    "a backslash before a tab box that GFM reads as words either way",
    "- a b\n  - [\t] c",
    0,
    {
      caret: 5,
      edits: [
        { end: 2, start: 2, text: "\n- " },
        { end: 10, start: 10, text: "\\" },
      ],
      intent: {
        bare: false,
        box: false,
        cut: 2,
        item: 0,
        kind: "split",
        lead: 0,
        start: true,
        words: 2,
      },
    },
  ],
  [
    "a backslash before a box on a later paragraph",
    "- a b\n\n  [ ] c",
    0,
    {
      caret: 5,
      edits: [
        { end: 2, start: 2, text: "\n- " },
        { end: 9, start: 9, text: "\\" },
      ],
      intent: {
        bare: false,
        box: false,
        cut: 2,
        item: 0,
        kind: "split",
        lead: 0,
        start: true,
        words: 2,
      },
    },
  ],
  [
    "a backslash before a box on a lazy line",
    "- a b\n  [ ] c",
    0,
    {
      caret: 5,
      edits: [
        { end: 2, start: 2, text: "\n- " },
        { end: 8, start: 8, text: "\\" },
      ],
      intent: {
        bare: false,
        box: false,
        cut: 2,
        item: 0,
        kind: "split",
        lead: 0,
        start: true,
        words: 2,
      },
    },
  ],
] as const) {
  test(`the newline contract refuses a plan that rewrites a line the key does not write: ${name}`, () => {
    expect(() => checkedNewline(text, plan, caret)).toThrow();
  });
}

// Where the key moves a block's lines, or the lines around them, a line that micromark and the box
// read as before the key keeps its bytes: a line of markers alone in a paragraph that a split
// moves into the new item, the marker of a quote's item under the words of an item it moves, and
// a line of markers alone in the split item's own words after a split at the start of its words.
// Where the key's text would still change a later block, it changes nothing, as for indented code
// before the quote.
for (const [text, caret, written] of [
  [
    "- a\n\n  b\n  b\n      -\n\n  c\n  c\n      -",
    3,
    { caret: 7, text: "- a\n\n- \n  b\n  b\n      -\n\n  c\n  c\n      -" },
  ],
  ["- x\n  - q\n    > - \n    > - b", 3, { caret: 6, text: "- x\n- \n  - q\n    > - \n    > - b" }],
  [
    "- - a\n\n    \tcode\n    -\n      > q\n    2. b",
    4,
    { caret: 9, text: "- - \n  - a\n\n    \tcode\n    -\n      > q\n    2. b" },
  ],
  [
    "- x\n\n      code\n  - q\n    > - \n    > - b",
    3,
    { caret: 3, text: "- x\n\n      code\n  - q\n    > - \n    > - b" },
  ],
] as const) {
  test(`the newline key keeps the bytes of a moved line that reads as before: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
  });
}

// In an item whose later paragraphs each have a line of markers alone under them, a split at the
// end of one of those paragraphs moves the rest into the new item, and Dispatch keeps the last
// line of markers in the paragraph above it, as it did before the key, so the plain form is
// written. A split at the start of such a paragraph frees only the runs around the moved lines,
// not the ones under the item's own words or the runs those free in turn.
const CHAINS = "- a\n  - - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n  1.";

test("the newline key keeps a line of markers absorbed into a moved later paragraph", () => {
  expect(pressedNewline(CHAINS, 46)).toEqual({
    caret: 49,
    text: "- a\n  - - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n- \n  1.\n  - - \n  b\n  1.",
  });
});

test("the newline key separates only the runs around the lines a split moves", () => {
  expect(pressedNewline(CHAINS, 45)).toEqual({
    caret: 46,
    text: "- a\n  - - \n  b\n  1.\n  - - \n  b\n\n  1.\n  - - \n- b\n\n  1.\n  - - \n  b\n\n  1.",
  });
});

// A split at the end of an item's words leaves the run above those words as it is: the words stay,
// and the run right under the new marker gets no blank line. A split at the start of the item
// right after such words moves that item, and Dispatch must read those words, the block just
// before it, as before the key, so the run above them is separated.
const RUNS = `- a\n${"  - - \n    1. 1.\n  b\n".repeat(4)}- Last x`;

test("the newline key leaves the run above the words a split ends", () => {
  expect(pressedNewline(RUNS, 24)).toEqual({
    caret: 27,
    text: "- a\n  - - \n    1. 1.\n  b\n- \n  - - \n    1. 1.\n  b\n\n  - - \n    1. 1.\n  b\n\n  - - \n    1. 1.\n  b\n- Last x",
  });
});

test("the newline key separates the run above the words just before the item it splits", () => {
  expect(pressedNewline(RUNS, 27)).toEqual({
    caret: 36,
    text: "- a\n\n  - - \n    1. 1.\n  b\n\n  - \n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n- Last x",
  });
  const groups = "  - - \n    - -\n  a\n  a\n      -\n";
  const text = `- - a\n${groups.repeat(3)}- end`;
  expect(pressedNewline(text, 70)).toEqual({
    caret: 79,
    text: `- - a\n${groups}\n${groups}\n  - \n${groups}- end`,
  });
});

// A new task after a task whose box a tab follows takes the same separator, and its words are the
// split item's words. A second tab there would put a blank in front of them.
test("the newline key gives a new task the tab its kept box has", () => {
  expect(pressedNewline("- [x]\t\n\n  more", 9)).toEqual({
    caret: 14,
    text: "- [x]\t\n\n- [ ]\tmore",
  });
});

test("the newline contract refuses a new task whose words gain a blank", () => {
  const plan: NewlinePlan = {
    caret: 15,
    edits: [{ end: 10, start: 8, text: "- [ ]\t\t" }],
    intent: {
      bare: false,
      box: true,
      cut: 10,
      item: 0,
      kind: "split",
      lead: 0,
      start: false,
      words: 10,
    },
  };
  expect(() => checkedNewline("- [x]\t\n\n  more", plan, 9)).toThrow();
});

// The newline key lifts the empty last item of a sublist into its parent's list, with that list's
// delimiter and the next number: later items keep their numbers, and CommonMark counts on, so Two
// is the list's third item.
test("the newline key lifts an empty sublist item into its parent's numbered list", () => {
  const text = "1. One\n   - x\n   - \n2. Two";
  const written = pressedNewline(text, 18);
  expect(written).toEqual({ caret: 17, text: "1. One\n   - x\n2. \n2. Two" });
  const list = (gfmTree(written.text) as ListNode).children?.[0];
  expect([list?.ordered, list?.start, list?.children?.map(itemWords)]).toEqual([
    true,
    1,
    ["One", "", "Two"],
  ]);
});

test("the newline key lifts the inner empty item of a numbered chain line under words", () => {
  expect(pressedNewline("- A\n\t1. -", 9)).toEqual({ caret: 16, text: "- A\n\n\t1.\n    1. " });
});

// A lift that keeps the lifted item's own marker, where the plan names the parent list's, reads as
// a list of its own between the parent's items.
test("the newline contract refuses a lift that writes another marker than its plan names", () => {
  const text = "1. One\n   - x\n   - \n2. Two";
  const plan: NewlinePlan = {
    caret: 16,
    edits: [{ end: 17, start: 14, text: "" }],
    intent: {
      item: 17,
      kind: "lift",
      moved: [{ at: 17, marker: "2.", to: { item: 0, kind: "beside" } }],
    },
  };
  expect(() => checkedNewline(text, plan, 18)).toThrow();
});

// A new task takes the blanks after the split task's box, which are no words; a footnote reference
// is one unit, so the caret stands at its nearer edge; a hard break of spaces inside marked words
// or a link opens the new item, written as a backslash; a tag the split leaves alone on a later
// line of the words stays an HTML block there. Where no form keeps every later block, the key
// changes nothing, also where only an escape after a number or a tab after a moved marker made
// the form differ, and where a removal would join two lists.
for (const [text, caret, written] of [
  ["- [ ]   a b", 9, { caret: 18, text: "- [ ]   a\n- [ ]    b" }],
  [
    "- P[^m]\n  - [ ] X\n    [^m]: note\n",
    4,
    { caret: 6, text: "- P\n- [^m]\n  - [ ] X\n    [^m]: note\n" },
  ],
  [
    "- Alpha\n- **Bravo  \nLazy**\n- Charlie",
    17,
    { caret: 24, text: "- Alpha\n- **Bravo**\n- **\\\nLazy**\n- Charlie" },
  ],
  [
    "- Alpha\n- [Bold  \n  text](https://x.y)\n- Charlie",
    15,
    { caret: 33, text: "- Alpha\n- [Bold](https://x.y)\n- [\\\n  text](https://x.y)\n- Charlie" },
  ],
  ["- a\n<b>t</b> x", 7, { caret: 10, text: "- a\n<b>\n- t</b> x" }],
  ["1. a\n<i>b</i>", 8, { caret: 12, text: "1. a\n<i>\n2. b</i>" }],
  ["  *\n        + a\n      1)", 2, { caret: 2, text: "  *\n        + a\n      1)" }],
  ["9. a\n\n   > -\t\n   > -  b", 4, { caret: 4, text: "9. a\n\n   > -\t\n   > -  b" }],
  [
    "> > - a b\n> >   - a b\n> > - Zed\n> > | - |\n     <div>",
    31,
    { caret: 31, text: "> > - a b\n> >   - a b\n> > - Zed\n> > | - |\n     <div>" },
  ],
  ["- ```\n+ \n- b", 8, { caret: 8, text: "- ```\n+ \n- b" }],
] as const) {
  test(`the newline key gives a passing form or changes nothing: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
  });
}

// A split may drop only spaces and tabs at its cut: an NBSP there is a word. The box intent writes
// one space after the box and keeps every mark of the words.
test("the newline contract refuses a split that drops an NBSP at its cut", () => {
  const plan = wordsSplit(0, 2, 6, [{ end: 6, start: 5, text: "\n- " }], 8);
  expect(() => checkedNewline("- one\u00a0two", plan, 6)).toThrow();
});

// Nor may it move a blank that is words across its cut: an NBSP or an em space stays on its own
// side, in the item the editor's Enter puts it in, and so does a code span's blank, which is code.
// Each plan cuts where the key does, its caret where its new item's words start.
for (const [name, text, caret, edits, at] of [
  [
    "an NBSP after the cut kept in the split item",
    "- one\u00a0two",
    5,
    [{ end: 6, start: 6, text: "\n- " }],
    9,
  ],
  [
    "an NBSP before the cut moved into the new item",
    "- one\u00a0two",
    6,
    [{ end: 5, start: 5, text: "\n- " }],
    8,
  ],
  [
    "an em space after the cut kept in the split item",
    "- one\u2003two",
    5,
    [{ end: 6, start: 6, text: "\n- " }],
    9,
  ],
  [
    "a code span's blank after the cut kept in the split item",
    "- a `b c` d",
    6,
    [{ end: 7, start: 7, text: "`\n- `" }],
    11,
  ],
  [
    "a code span's blank before the cut moved into the new item",
    "- a `b c` d",
    7,
    [{ end: 6, start: 6, text: "`\n- `" }],
    11,
  ],
] as const) {
  test(`the newline contract refuses a split that moves a blank across its cut: ${name}`, () => {
    const plan = wordsSplit(0, 2, caret, edits, at);
    expect(() => checkedNewline(text, plan, caret)).toThrow("words are not kept");
  });
}

test("the newline contract refuses a box intent that drops a mark", () => {
  const plan: NewlinePlan = {
    caret: 6,
    edits: [
      { end: 7, start: 5, text: " " },
      { end: 10, start: 8, text: "" },
    ],
    intent: { kind: "box", words: 2 },
  };
  expect(() => checkedNewline("- [x]**a**", plan, 5)).toThrow();
});

// A removal leaves the emptied line in the quote, item or footnote the removed item stood in: a word
// typed there begins a paragraph of that holder. In a footnote's definition the line keeps the four
// columns the definition takes on its later lines.
test("the newline key's removal keeps the emptied line in a footnote's definition", () => {
  expect(pressedNewline("[^1]: - a\n    - ", 16)).toEqual({ caret: 15, text: "[^1]: - a\n\n    " });
});

// A removal that leaves its line outside the quote it stood in, or a caret past the start of the
// words the split gives the new item, is the plan's own error and no reason to change nothing: the
// contract throws, naming the case.
test("the newline contract throws on a removal that moves the line out of its quote", () => {
  const plan: NewlinePlan = {
    caret: 7,
    edits: [{ end: 10, start: 6, text: "\n" }],
    intent: { blankLines: [], item: 8, kind: "remove" },
  };
  expect(() => checkedNewline("> - a\n> - ", plan, 10)).toThrow("removed item's holder");
});

for (const caret of [10, 12]) {
  test(`the newline contract throws on a split whose caret stands inside the new item's words: at ${caret}`, () => {
    const plan = wordsSplit(0, 2, 5, [{ end: 6, start: 5, text: "\n-  " }], caret);
    expect(() => checkedNewline("- one two", plan, 5)).toThrow("does not begin");
  });
}

// Before the new marker, the typed word joins the words above and the new item reads as words: the
// caret stands where the intent puts none, the plan's own error, so the contract throws rather than
// change nothing.
test("the newline contract throws where the word typed at the caret takes in the new item", () => {
  const plan = wordsSplit(0, 2, 5, [{ end: 6, start: 5, text: "\n-  " }], 6);
  expect(() => checkedNewline("- one two", plan, 5)).toThrow("does not begin");
});

// GFM reads `[\t]` as a task's box only where its tab takes one column, so a wider number that
// moves a later line opening an item's words with one makes words a task, or a task words. Check 1
// compares every item's task state. A plan that moves words a task's box as they stand, with no
// backslash before them, fails, and with no other form the contract throws, naming it; a task's
// box that the key keeps as it stands and the move makes words fails in every form as
// `keptTabBox`, and the key changes nothing.
const TAB_BOX_MOVES = {
  task: {
    edits: [
      { end: 4, start: 4, text: "\n100. " },
      { end: 10, start: 6, text: "     " },
    ],
    plan: 10,
    text: "99. a\n    - [\t] b",
    words: 4,
  },
  words: {
    edits: [
      { end: 3, start: 3, text: "\n10. " },
      { end: 8, start: 5, text: "    " },
    ],
    plan: 8,
    text: "9. a\n   - [\t] b",
    words: 3,
  },
} as const;

/** The split at the start of the words of the item at 0 in `move`, its plain form as `edits`. */
function tabBoxPlan(move: (typeof TAB_BOX_MOVES)[keyof typeof TAB_BOX_MOVES]): NewlinePlan {
  const { edits, plan, words } = move;
  const intent = { bare: false, box: false, cut: words, item: 0, lead: 0, start: true, words };
  return { caret: plan, edits, intent: { ...intent, kind: "split" } };
}

test("the newline contract throws on a move that makes words a task's box", () => {
  const move = TAB_BOX_MOVES.words;
  expect(() => checkedNewline(move.text, tabBoxPlan(move), 0)).toThrow("task state");
});

test("the newline contract changes nothing where a move would make a kept tab box's task words", () => {
  const move = TAB_BOX_MOVES.task;
  expect(checkedNewline(move.text, tabBoxPlan(move), 0)).toEqual({
    caret: 0,
    end: 0,
    start: 0,
    text: "",
  });
});

// A `[\t]` box alone that opens an item's words, which a move takes to a column where GFM reads a
// task's box, gets a backslash, as the editor writes it: a word typed after it later would make it
// a task.
for (const [text, caret, written] of [
  ["8. a\n9. b\n   - [\t]", 9, { caret: 14, text: "8. a\n9. b\n10. \n    - \\[\t]" }],
  [
    "8. a\n9. b\n   - [\t]\n   - c",
    9,
    { caret: 14, text: "8. a\n9. b\n10. \n    - \\[\t]\n    - c" },
  ],
] as const) {
  test(`the newline key escapes a moved tab box alone that would read as a task: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
  });
}

// A footnote's definition that an item holds on a later line stands at that item's content column,
// and so does it in the item a split moves it into, where it stays a definition.
for (const [text, caret, written] of [
  [
    "- P[^m]\n  - [ ] X\n    [^m]: note\n",
    17,
    { caret: 26, text: "- P[^m]\n  - [ ] X\n  - [ ] \n    [^m]: note\n" },
  ],
  [
    "- P[^m]\n  - X\n    [^m]: note\n",
    13,
    { caret: 18, text: "- P[^m]\n  - X\n  - \n    [^m]: note\n" },
  ],
  [
    "* P\n\n  *\n    [^a]: note\n* Q[^a]\n",
    5,
    { caret: 13, text: "* P\n\n  *\n  * \n    [^a]: note\n* Q[^a]\n" },
  ],
] as const) {
  test(`the newline key keeps a footnote's definition an item holds: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
  });
}

// A list on the first line of a footnote's definition that an item holds stands in the definition,
// past its label: a new line of that list takes the item's content column and the definition's four
// columns, as the editor's Enter writes it. An empty item removed there, or in a list on a later
// line of such a definition, leaves its line in the definition, past those columns.
for (const [text, caret, written] of [
  ["- x\n\n  [^1]: - a\n", 16, { caret: 25, text: "- x\n\n  [^1]: - a\n      - \n" }],
  ["- x\n\n  [^1]: - a\n", 15, { caret: 24, text: "- x\n\n  [^1]: - \n      - a\n" }],
  ["- x\n  [^1]: - a", 15, { caret: 24, text: "- x\n  [^1]: - a\n      - " }],
  ["1. x\n   [^1]: - a", 16, { caret: 27, text: "1. x\n\n   [^1]: - \n       - a" }],
  [
    "- x\n  [^1]: - a\n        - b",
    15,
    { caret: 24, text: "- x\n  [^1]: - a\n      - \n        - b" },
  ],
  [
    "- P\n  - X\n    [^m]: - a\n",
    23,
    { caret: 34, text: "- P\n  - X\n    [^m]: - a\n        - \n" },
  ],
  ["- P\n  [^1]: - a\n      - ", 24, { caret: 23, text: "- P\n  [^1]: - a\n\n      " }],
  [
    "- x\n  [^1]: y\n      - a\n      - ",
    32,
    { caret: 31, text: "- x\n  [^1]: y\n      - a\n\n      " },
  ],
  ["- [^1]: x\n      - a\n      - ", 27, { caret: 27, text: "- [^1]: x\n      - a\n\n      " }],
  [
    "- [^1]: x\n      - a\n      - \n      - b",
    27,
    { caret: 27, text: "- [^1]: x\n      - a\n\n      \n\n      - b" },
  ],
] as const) {
  test(`the newline key keeps a list on a footnote's first line in the definition an item holds: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
  });
}

// A task on a footnote definition's first line whose words open on the next line, split before
// those words, keeps its box on a new marker line that takes the definition's four columns in
// place of its label, and its words move only as far as a number that gains a digit moves them:
// GFM reads the result as it reads the editor's Enter there, `[^9]: 99.` over `100. [ ] a`. A
// `[\t]` box that the move makes words keeps its bytes, so the key changes nothing there.
for (const [text, carets, written] of [
  [
    "[^9]: 99. [ ]\n        a",
    [0, 6, 13, 22],
    { caret: 37, text: "[^9]: 99. [ ] \n    100. [ ]\n         a" },
  ],
  ["[^9]: 9. [ ]\n       a", [0, 20], { caret: 34, text: "[^9]: 9. [ ] \n    10. [ ]\n        a" }],
  [
    "[^9]: 99) [ ]\n        a",
    [0, 22],
    { caret: 37, text: "[^9]: 99) [ ] \n    100) [ ]\n         a" },
  ],
  [
    "[^9]: 99. [x]\n        a b",
    [0, 22],
    { caret: 37, text: "[^9]: 99. [ ] \n    100. [x]\n         a b" },
  ],
  [
    "[^9]:  9. [ ]\n        a",
    [0, 22],
    { caret: 36, text: "[^9]:  9. [ ] \n    10. [ ]\n         a" },
  ],
  [
    "[^9]: 99. [ ]\n        a\n        b",
    [0, 22],
    { caret: 37, text: "[^9]: 99. [ ] \n    100. [ ]\n         a\n         b" },
  ],
  [
    "> [^9]: 99. [ ]\n>         a",
    [0, 26],
    { caret: 43, text: "> [^9]: 99. [ ] \n>     100. [ ]\n>          a" },
  ],
  [
    "- [^9]: 99. [ ]\n          a",
    [2, 26],
    { caret: 43, text: "- [^9]: 99. [ ] \n      100. [ ]\n           a" },
  ],
  ["[^9]: 99. [\t]\n        a", [0, 22], undefined],
  ["[^9]: 99) [\t]\n        a", [0, 22], undefined],
  ["[^9]: 1. [ ]\n       a", [0], { caret: 32, text: "[^9]: 1. [ ] \n    2. [ ]\n       a" }],
  ["[^9]: 10. [ ]\n        a", [0], { caret: 35, text: "[^9]: 10. [ ] \n    11. [ ]\n        a" }],
  ["[^9]: - [ ]\n      a", [0], { caret: 29, text: "[^9]: - [ ] \n    - [ ]\n      a" }],
  ["[^9]: 99. [ ] a", [6], { caret: 28, text: "[^9]: 99. [ ] \n    100. [ ] a" }],
  ["[^9]: 99. a\n        b", [6], { caret: 20, text: "[^9]: 99. \n    100. a\n         b" }],
] as const) {
  for (const caret of carets) {
    test(`the newline key splits before a definition's task's words below its box: ${JSON.stringify(text)} at ${caret}`, () => {
      expect(pressedNewline(text, caret)).toEqual(written ?? { caret, text });
    });
  }
}

// At the start of a later line of marked words, Unicode whitespace that ends the line above, which
// CommonMark keeps, stays after the closing delimiters of the marks.
for (const blank of ["\u3000", "\u00a0", "\u2003"]) {
  test(`the newline key keeps a ${JSON.stringify(blank)} that ends the line above a split`, () => {
    expect(pressedNewline(`- **Bold${blank}\n  text**`, 10)).toEqual({
      caret: 16,
      text: `- **Bold**${blank}\n- **text**`,
    });
  });
}

// A block a split moves into the new item moves as far as its first line: past the backslash that
// escapes a table's header row, which would else read as the delimiter row of the new item's
// words, and from the column of a tab whose columns the item's indent shares. The editor's Enter
// there gives the new item the words after the caret and the table or HTML block, and the word
// typed at the caret reads as the editor's.
for (const [text, caret, written] of [
  [
    "- Alpha | Xeno | Yak\n  -|-\n  -|-",
    7,
    { caret: 10, text: "- Alpha\n-  | Xeno | Yak\n   \\-|-\n   -|-" },
  ],
  [
    "- Alpha | Xeno | Yak\n  -|-\n  -|-",
    9,
    { caret: 12, text: "- Alpha |\n-  Xeno | Yak\n   \\-|-\n   -|-" },
  ],
  [
    "- a | x | y\n  --|--\n  --|--\n  1 | 2",
    5,
    { caret: 8, text: "- a |\n-  x | y\n   \\--|--\n   --|--\n   1 | 2" },
  ],
  ["- z\n-  a\n\t <div>\n\t x", 8, { caret: 11, text: "- z\n-  a\n- \n    <div>\n    x" }],
] as const) {
  test(`the newline key moves a block into the new item as far as its first line: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
  });
}

// A task whose box ends its line with a hard break of spaces opens its words with that break. A
// split right after it, at the end of the box's line or before the words on the next line, leaves
// the checked item the break, which an empty link keeps a break, and gives the new unchecked item,
// whose box takes one space, the words, the caret before them, as the editor's Enter does: a word
// typed there begins the new task's words.
for (const [text, caret, written] of [
  ["- [x]  \n  a\n- c", 7, { caret: 21, text: "- [x]  \n  []()\n- [ ] a\n- c" }],
  ["- [x]  \n  a\n- c", 8, { caret: 21, text: "- [x]  \n  []()\n- [ ] a\n- c" }],
  ["- [x]  \n  a\n- c", 9, { caret: 21, text: "- [x]  \n  []()\n- [ ] a\n- c" }],
  ["- [x]  \n  a\n- c", 10, { caret: 21, text: "- [x]  \n  []()\n- [ ] a\n- c" }],
  ["- [x]  \n  a b\n- c", 10, { caret: 21, text: "- [x]  \n  []()\n- [ ] a b\n- c" }],
] as const) {
  test(`the newline key splits after the hard break a task's box opens its words with: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
  });
}

// At the end of words that a hard break of spaces ends, in an item whose marker's padding is wider
// than one space, the key writes the break as a backslash that opens the new item's words, as the
// editor's Enter does, and the caret stands before it: that break is no blank the key drops.
for (const [text, caret, written] of [
  ["-   a  \n    b", 5, { caret: 10, text: "-   a\n-   \\\n    b" }],
  ["-   a  \n    b", 6, { caret: 10, text: "-   a\n-   \\\n    b" }],
  ["-  a  \n   b", 4, { caret: 8, text: "-  a\n-  \\\n   b" }],
  ["-  a  \n   b", 5, { caret: 8, text: "-  a\n-  \\\n   b" }],
  ["1.  a  \n    b", 5, { caret: 10, text: "1.  a\n2.  \\\n    b" }],
  ["-   **a  \n    b**", 7, { caret: 16, text: "-   **a**\n-   **\\\n    b**" }],
  ["> -   a  \n>     b", 7, { caret: 14, text: "> -   a\n> -   \\\n>     b" }],
  ["[^1]: -   a  \n        b", 11, { caret: 20, text: "[^1]: -   a\n    -   \\\n        b" }],
] as const) {
  test(`the newline key writes a hard break that ends the words as a backslash: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
  });
}

// A link whose words after the cut are a blank, written `[ ](address)` in the new item, opens the
// new item's words though they look like a task's box: the caret stands after its opening bracket,
// before the blank, as in any link, and the word typed there begins the link's words.
test("the newline key keeps a link's blank in the new item and the caret before it", () => {
  const text = "9. [Bold](https://x.y)\n10. [| ](https://x.y)\n    more";
  expect(pressedNewline(text, 29)).toEqual({
    caret: 49,
    text: "9. [Bold](https://x.y)\n10. [|](https://x.y)\n11. [ ](https://x.y)\n    more",
  });
});

// At the start of a bare web address in bold words, the editor's new item holds the address as a
// link, and the words typed there stay in it. A word typed before the address in the textarea ends
// the address, and with it the backslash that let the bold close: the word begins the new item's
// words but changes them, so the key changes nothing, wherever the caret stands in the address.
for (const [text, carets] of [
  ["- **see https://x.y\\**\n- |\n  **more**", [8, 9, 10, 11, 12, 13, 14]],
  ["- **see https://x.y\\**\n- | **more**", [8, 11, 14]],
  ["- **see https://x.y\\**\n-  **more**", [11, 12]],
  ["- **see https://x.y\\**\n- \n  **more**", [11, 12]],
] as const) {
  for (const caret of carets) {
    test(`the newline key changes nothing before a bare address that a typed word ends: ${JSON.stringify(text)} at ${caret}`, () => {
      expect(pressedNewline(text, caret)).toEqual({ caret, text });
    });
  }
}
