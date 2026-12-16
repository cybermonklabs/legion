/**
 * The newline key's one edit contract: each result reads as the intent the key names, for the
 * box and for Dispatch's readers, and the first of its four forms that passes is written.
 */

import { expect, test } from "bun:test";

import {
  blockWords,
  firstItem,
  type GfmItem,
  gfmItems,
  gfmTree,
} from "../../__tests__/markdown-list-items";
import { boxBlocks } from "./textarea-list-box-reading";
import type { SourceEdit } from "./textarea-list-edits";
import { applyNewlineEdit, pressedNewline, typeMore, typeZed } from "./textarea-list-fixture";
import { checkedNewline, type NewlinePlan } from "./textarea-list-newline-intent";

/** The text `marked` holds without its `‸`, and the caret where the `‸` stands. */
function marked(text: string) {
  return { caret: text.indexOf("‸"), text: text.replace("‸", "") };
}

// Where a line of markers alone that the box reads as empty items right under an item's words
// (difference (2) of R7) holds the split item's place, holds an item the key names, or stands
// right before one, also across ordinary empty items between them, Dispatch's readers read that
// line as words or as a heading's underline. The key then writes the form with a blank line before
// that line, where both readings read every item the key names under the same holder, and no
// earlier paragraph becomes a heading. An empty item that holds a sublist splits, as the editor's
// Enter does: with the plain form where no such line stands there, and also where such a line
// supplies it, on its one marker or on the inner one of two. Indented code in the chain item that
// holds the split item stays that item's code while the new item reads as an item.
for (const [row, before, after] of [
  [
    "a split item with a child, in a star chain item",
    "- A\n  *\n    - ‸C\n      - D",
    "- A\n\n  *\n    - \n    - ‸C\n      - D",
  ],
  [
    "a numbered split item with a child, in a numbered chain item",
    "1. A\n   1. \n      1. ‸C\n         1. D",
    "1. A\n\n   1. \n      1. \n      2. ‸C\n         1. D",
  ],
  [
    "a split item in a chain under an item that another chain holds",
    "- Z\n  - \n    1. A\n       1. \n          1. ‸C",
    "- Z\n  - \n    1. A\n\n       1. \n          1. \n          2. ‸C",
  ],
  [
    "a split item whose next item holds a chain line",
    "1. A\n   1. \n      1. ‸C\n      2. D\n         1. ",
    "1. A\n\n   1. \n      1. \n      2. ‸C\n      2. D\n         1. ",
  ],
  [
    "two empty numbered chain levels",
    "1. A\n   1.\n      1.\n         1. ‸C",
    "1. A\n\n   1.\n      1.\n         1. \n         2. ‸C",
  ],
  [
    "two empty bullet chain levels",
    "- A\n  *\n    *\n      - ‸C",
    "- A\n\n  *\n    *\n      - \n      - ‸C",
  ],
  ["a quote in a star chain item", "- A\n  *\n    > - ‸C", "- A\n\n  *\n    > - \n    > - ‸C"],
  ["a quote in a plus chain item", "+ A\n  +\n    > - ‸C", "+ A\n\n  +\n    > - \n    > - ‸C"],
  [
    "an empty item on its own line that holds a sublist",
    "- Alpha\n\n  - ‸\n    - Bravo",
    "- Alpha\n\n  - \n  - ‸\n    - Bravo",
  ],
  [
    "an empty item on its own line that holds a sublist, then a paragraph",
    "- Alpha\n\n  - ‸\n    - Bravo\n\n    later",
    "- Alpha\n\n  - \n  - ‸\n    - Bravo\n\n    later",
  ],
  [
    "an empty item with a sublist, under a star chain item",
    "* Alpha\n  * \n    * ‸\n      * Bravo",
    "* Alpha\n\n  * \n    * \n    * ‸\n      * Bravo",
  ],
  [
    "an empty item with a sublist, under a plus chain item",
    "+ Alpha\n  + \n    + ‸\n      + Bravo",
    "+ Alpha\n\n  + \n    + \n    + ‸\n      + Bravo",
  ],
  [
    "an empty item with a sublist, under a numbered chain item",
    "1. Alpha\n   1. \n      1. ‸\n         1. Bravo",
    "1. Alpha\n\n   1. \n      1. \n      2. ‸\n         1. Bravo",
  ],
  [
    "an empty dash item with a sublist, under a star chain item",
    "- Alpha\n  *\n    - ‸\n      - Bravo",
    "- Alpha\n\n  *\n    - \n    - ‸\n      - Bravo",
  ],
  [
    "indented code in the chain item that holds the split item",
    "- A\n  - -\n\n        code\n    - ‸C",
    "- A\n\n  - -\n\n        code\n    - \n    - ‸C",
  ],
  [
    "a supplied run before ordinary empty numbered siblings",
    "- A\n  1. \n  2. \n  3. ‸C",
    "- A\n\n  1. \n  2. \n  3. \n  4. ‸C",
  ],
  [
    "a numbered marker read as the split item's words",
    "- Alpha\n- Zed\n  - ‸2. Kid\n- Charlie",
    "- Alpha\n- Zed\n\n  - \n  - ‸2\\. Kid\n- Charlie",
  ],
  [
    "the inner empty item of two dash markers, over a sublist",
    "- Alpha\n  - - ‸\n      - Bravo",
    "- Alpha\n\n  - - \n    - ‸\n      - Bravo",
  ],
  [
    "the inner empty item of two star markers, over a sublist",
    "* Alpha\n  * * ‸\n      * Bravo",
    "* Alpha\n\n  * * \n    * ‸\n      * Bravo",
  ],
  [
    "the inner empty item of two numbered markers, over a sublist",
    "1. Alpha\n   1. 1. ‸\n         1. Bravo",
    "1. Alpha\n\n   1. 1. \n      2. ‸\n         1. Bravo",
  ],
  [
    "a supplied empty item over a sublist, in a holder that another chain holds",
    "- Z\n  - \n    1. A\n       1. ‸\n          1. C",
    "- Z\n  - \n    1. A\n\n       1. \n       2. ‸\n          1. C",
  ],
] as const) {
  test(`the newline key splits at the start of the words with the form both readings read: ${row}`, () => {
    const from = marked(before);
    expect(pressedNewline(from.text, from.caret)).toEqual(marked(after));
  });
}

// The last empty item of a sublist, one that holds nothing, moves out one level. Where the line it
// leaves, or the line right before it in its new holder, is a line of markers alone that
// Dispatch's readers read as words or a heading's underline, the blank line goes before that line:
// a blank line before the lifted item's own line would leave the item before it unread and the
// words above a heading. So it does before a line of list markers alone that the lift leaves
// directly under words, also where no run stood there before the key, as where the lifted task's
// box stood on that line.
for (const [row, before, after] of [
  ["a numbered chain line in a quote", "> - b\n>   1. -‸", "> - b\n>\n>   1.\n>   - ‸"],
  ["a numbered chain line after a tab", "- A\n\t1. -‸", "- A\n\n\t1.\n    - ‸"],
  ["a numbered item under a star chain item", "1. A\n   * \n      2. ‸", "1. A\n\n   * \n   2. ‸"],
  [
    "the ordinary empty sibling after the supplied star item",
    "* Alpha\n  * \n‸  * ",
    "* Alpha\n\n  * \n* ‸",
  ],
  [
    "the ordinary empty sibling after a supplied item inside a quote",
    "> * Alpha\n>   * \n>   * ‸",
    "> * Alpha\n>\n>   * \n> * ‸",
  ],
  [
    "a task's markers left under words",
    "- Parent\n- First\n  - - ‸[ ] \n  - Tail",
    "- Parent\n- First\n\n  -\n  - [ ] ‸\n  - Tail",
  ],
  [
    "a task's markers left under words, the caret after its box",
    "- Parent\n- First\n  - - [ ] ‸\n  - Tail",
    "- Parent\n- First\n\n  -\n  - [ ] ‸\n  - Tail",
  ],
  [
    "markers left under a task's box",
    "  - 1.\n-\n* a\n    1.\n        -\n      - [ ]\n   - -‸",
    "  - 1.\n-\n* a\n    1.\n        -\n      - [ ]\n\n   -\n   - ‸",
  ],
  [
    "markers left under the empty item they stood in",
    "- A\n   2. \n       - - ‸\n   1. ",
    "- A\n\n   2. \n       -\n       - ‸\n   1. ",
  ],
  [
    "markers left under an empty item that Dispatch reads as words",
    "- a\n   1. -\n        - -‸\n2.\n    b\n   a",
    "- a\n\n   1. -\n        -\n        - ‸\n2.\n    b\n   a",
  ],
  [
    "markers left under the empty item they stood in, the caret before the line's last blank",
    "- A\n   2. \n       - -‸ \n       1. ",
    "- A\n\n   2. \n       -\n       - ‸\n       1. ",
  ],
  [
    "markers left under a quoted empty item: form 3 passes, so the indented-code refusal does not apply",
    ">+ A\n>\t- \n>\t    1. -‸\n>\t  * \n>\t  \t1. -",
    ">+ A\n>\n>\t- \n>\t    1.\n>       - ‸\n>\t  * \n>\t  \t1. -",
  ],
] as const) {
  test(`the newline key lifts an empty item with the form both readings read: ${row}`, () => {
    const from = marked(before);
    expect(pressedNewline(from.text, from.caret)).toEqual(marked(after));
  });
}

test("the newline contract discovers the supplied run the lifted item left", () => {
  const text = "* Alpha\n  * \n  * ";
  const plan: NewlinePlan = {
    caret: 15,
    edits: [{ end: 15, start: 13, text: "" }],
    intent: { item: 15, kind: "lift", moved: [{ at: 15, to: { item: 0, kind: "beside" } }] },
  };
  const edited = applyNewlineEdit(text, checkedNewline(text, plan, 13));
  expect(edited).toEqual({ caret: 16, text: "* Alpha\n\n  * \n* " });
  expect(gfmItems(edited.text)).toEqual([
    ["Alpha", null, 1, null],
    ["", "Alpha", 2, null],
    ["", null, 1, null],
  ]);
});

test("the newline key finds the supplied run before a predecessor's own paragraph", () => {
  const items: readonly GfmItem[] = [
    ["", null, 1, null],
    ["Maple", null, 1, null],
    ["", "Maple", 2, null],
    ["", "Maple", 2, null],
    ["Child", "Maple", 2, null],
  ];
  const result = pressedNewline("- \n- Maple\n  *\n  extra\n    - Child", 23);
  expect(result).toEqual({
    caret: 38,
    text: "- \n- Maple\n\n  *\n  extra\n\n    - \n    - Child",
  });
  expect(gfmItems(result.text)).toEqual(items);
  expect(gfmItems(typeZed(result.text, result.caret))).toEqual([
    ...items.slice(0, -1),
    ["ZedChild", "Maple", 2, null],
  ]);
});

test("the newline key removes a marker after a supplied predecessor with the run separator", () => {
  const result = pressedNewline("- A\n  1.\n\n  2. \n  3. C", 15);
  expect(result).toEqual({ caret: 13, text: "- A\n\n  1.\n\n  \n\n  3. C" });
  const typed = typeZed(result.text, result.caret);
  expect(gfmItems(typed)).toEqual([
    ["A", null, 1, null],
    ["", "A", 2, null],
    ["C", "A", 2, null],
  ]);
  expect(blockWords(firstItem(gfmTree(typed)))).toEqual(["A", "list", "Zed", "list"]);
});

test("the newline key splits a logically empty outer chain whose parent has later blocks", () => {
  const before = "- a\n  - - \n  b\n  - - \n  b";
  for (const caret of [4, 5, 6, 7, 8]) {
    expect(pressedNewline(before, caret)).toEqual({
      caret: 14,
      text: "- a\n\n  - \n  - - \n  b\n\n  - - \n  b",
    });
  }
  for (const caret of [15, 16, 17, 18, 19]) {
    expect(pressedNewline(before, caret)).toEqual({
      caret: 26,
      text: "- a\n\n  - - \n  b\n\n  - \n  - - \n  b",
    });
  }
});

test("the newline key splits a logically empty last outer chain and keeps its child marker", () => {
  const before = "- A\n  - - ";
  for (const caret of [4, 5, 6, 7, 8]) {
    const result = pressedNewline(before, caret);
    expect(result).toEqual({ caret: 14, text: "- A\n\n  - \n  - - " });
    expect(gfmItems(result.text)).toEqual([
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["", "A", 2, null],
      ["", "", 3, null],
    ]);
    expect(gfmItems(typeMore(result.text, result.caret))).toEqual([
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["More", "A", 2, null],
      ["", "More", 3, null],
    ]);
  }
});

test("the newline key splits a nonlast logically empty outer chain", () => {
  const result = pressedNewline("- A\n  - - \n  - Tail", 4);
  expect(gfmItems(result.text)).toEqual([
    ["A", null, 1, null],
    ["", "A", 2, null],
    ["", "A", 2, null],
    ["", "", 3, null],
    ["Tail", "A", 2, null],
  ]);
  expect(gfmItems(typeMore(result.text, result.caret))).toEqual([
    ["A", null, 1, null],
    ["", "A", 2, null],
    ["More", "A", 2, null],
    ["", "More", 3, null],
    ["Tail", "A", 2, null],
  ]);
});

test("the newline key preserves the supplied child's column across a counted number boundary", () => {
  const result = pressedNewline("9. Parent\n   1. ", 0);
  expect(result.text.slice(result.caret)).toMatch(/^Parent/);
  expect(gfmItems(result.text)).toEqual([
    ["", null, 1, null],
    ["Parent\n1.", null, 1, null],
  ]);
  const kept = firstItem({ children: boxBlocks(result.text), type: "root" }, (item) =>
    blockWords(item).includes("Parent")
  );
  expect(kept?.children).toMatchObject([
    { children: [{ type: "text", value: "Parent" }], type: "paragraph" },
    { children: [{ children: [], type: "listItem" }], type: "list" },
  ]);
  expect(gfmItems(typeZed(result.text, result.caret))).toEqual([
    ["", null, 1, null],
    ["ZedParent\n1.", null, 1, null],
  ]);
});

test("the newline key keeps the complete absorbed footprint before a following marker", () => {
  const before = "* Alpha\n  *\n  extra";
  const result = pressedNewline(before, before.length);
  expect(result.text.slice(0, before.length)).toBe(before);
  expect(gfmItems(result.text)).toEqual([
    ["Alpha\n*\nextra", null, 1, null],
    ["", null, 1, null],
  ]);
  expect(gfmItems(typeZed(result.text, result.caret))).toEqual([
    ["Alpha\n*\nextra", null, 1, null],
    ["Zed", null, 1, null],
  ]);
});

// Each paragraph an item holds right among its own blocks is the item's own: the key at the end
// of a later paragraph starts a new item after the item, and at the start of one gives that
// paragraph and everything after it to a new item, the earlier paragraphs staying in the item.
for (const [before, after] of [
  ["- One\n\n  more‸", "- One\n\n  more\n- ‸"],
  ["- One\n\n  ‸Two", "- One\n\n- ‸Two"],
  ["1. One\n\n   ‸Two", "1. One\n\n2. ‸Two"],
] as const) {
  test(`the newline key splits at a later paragraph of an item: ${JSON.stringify(before)}`, () => {
    const from = marked(before);
    expect(pressedNewline(from.text, from.caret)).toEqual(marked(after));
  });
}

// A split keeps the words on each side of it as words. Where it leaves list markers alone on the
// split item's last line, as `2. ` once `eggs` goes, the box would read them as an empty item, so a
// backslash goes before the number's `.` or `)`. Where a later line of the split paragraph would
// open a block once the key moves it to the new item's content column, as `- kid2` four columns
// past a quote's content, a backslash goes before its bullet. A line of markers alone right under
// an item's words, as `+` under `a`, the box reads as an empty item already, so it gets none. Nor
// does markers alone left on a lazy line, as `\t-` under a task's box: short of the item's content
// column, both readings read it as more of the item's words. GFM reads the words of each item.
for (const [before, after, items] of [
  [
    "- Buy milk\n  2. ‸eggs",
    "- Buy milk\n  2\\. \n- ‸eggs",
    [
      ["Buy milk\n2.", null, 1, null],
      ["eggs", null, 1, null],
    ],
  ],
  [
    "- a\n  10. ‸b",
    "- a\n  10\\. \n- ‸b",
    [
      ["a\n10.", null, 1, null],
      ["b", null, 1, null],
    ],
  ],
  [
    "1. one\n   2) ‸two",
    "1. one\n   2\\) \n2. ‸two",
    [
      ["one\n2)", null, 1, null],
      ["two", null, 1, null],
    ],
  ],
  [
    ">\t-\ta‸\n>\t  - kid\n>\t  - kid2",
    ">\t-\ta\n>   - ‸\n>     \\- kid\n>     \\- kid2",
    [
      ["a", null, 1, null],
      ["- kid\n- kid2", null, 1, null],
    ],
  ],
  [
    "- Alpha\n- Zed‸\n  - 2. Kid\n- Charlie",
    "- Alpha\n- Zed\n- ‸\n  - 2\\. Kid\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["2. Kid", "", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha‸ [r]: https://x.y\n- Charlie",
    "- Alpha\n- ‸ \\[r]: https://x.y\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["[r]: https://x.y", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  -    Zed‸\n       - Bravo\n      - Kid\n- Charlie",
    "- Alpha\n  -    Zed\n  - ‸\n    - Bravo\n      \\- Kid\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["Bravo\n- Kid", "", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "\n>* a\n‸\t- 1.\n>     + a\n>         +",
    "\n>* a\n>* ‸\\- 1.\n>     + a\n>         +",
    [
      ["a", null, 1, null],
      ["- 1.", null, 1, null],
      ["a\n+", "- 1.", 2, null],
    ],
  ],
  [
    "   - [ ]\n\t-‸ -\n      1)\n   b\n      code\n\t1)",
    "   - [ ]\n\t-\n   - [ ] ‸ -\n      1)\n   b\n      code\n\t1)",
    [
      ["-", null, 1, false],
      [" -\n1)\nb\ncode\n1)", null, 1, false],
    ],
  ],
  [
    "   - [ ]\n\t- ‸-\n      1)\n   b\n      code\n\t1)",
    "   - [ ]\n\t- \n   - [ ] ‸-\n      1)\n   b\n      code\n\t1)",
    [
      ["-", null, 1, false],
      ["-\n1)\nb\ncode\n1)", null, 1, false],
    ],
  ],
] as const) {
  test(`the newline key keeps the split paragraph's lines as words: ${JSON.stringify(before)}`, () => {
    const from = marked(before);
    const edited = pressedNewline(from.text, from.caret);
    expect(edited).toEqual(marked(after));
    expect(gfmItems(edited.text)).toEqual(items);
  });
}

// The new item's own words are the lines it opens with before any block that stood after the
// split paragraph, also where they stand after blank lines: a task's new box there, over the code
// the item held, is the new item's.
test("the newline key after a task's words before blank lines and its code gives the new item a box", () => {
  const from = marked("- [ ]\tb‸\n\n\t  code");
  expect(pressedNewline(from.text, from.caret)).toEqual(marked("- [ ]\tb\n\n- [ ] ‸\n\n\t  code"));
});

// A blank line a form puts in carries the quotes that hold the line break it goes at, whether or
// not the plain form reads an item on the next line: after a definition in a quote, the empty item
// a split at the start leaves reads as an item only after a blank line, which stays in the quote.
test("the newline key at the start of an item's words after a definition in a quote", () => {
  const from = marked("> [r]: /u\n> - ‸b");
  const edited = pressedNewline(from.text, from.caret);
  expect(gfmItems(edited.text)).toEqual([
    ["", null, 1, null],
    ["b", null, 1, null],
  ]);
  expect(edited.text.slice(edited.caret)).toBe("b");
});

// Check 2 reads the item right before an affected item by its own words: where a difference-(2)
// line under them, which the key does not touch, makes Dispatch read them as a heading, the item
// still has them, so a split after the next item writes its plain form, as on the 80-topic outline
// of `textarea-list-source-reading.test.ts`.
test("the newline key keeps an unrelated empty chain under the preceding item's words", () => {
  const from = marked("- Topic\n  - \n- Last‸");
  expect(pressedNewline(from.text, from.caret)).toEqual(marked("- Topic\n  - \n- Last\n- ‸"));
});

// Check 2 compares the block just before an affected item too, but not one that Dispatch read
// otherwise before the key only because its reader held indented code open at its place, and
// reads just as before after the key, where it reads every affected item and its holder as the
// intent says: the quote's first `- ` stays the words `-`, and the key writes form 2. A block
// that Dispatch read otherwise for another cause, as a run its paragraph takes in, is still
// compared, and the form that separates that run stays (form 3, below).
test("the newline key keeps Dispatch's reading of a block before the item that code held open", () => {
  const from = marked("- a\n  -\n\n      code\n  - > - \n    > ‸- b");
  expect(pressedNewline(from.text, from.caret)).toEqual(
    marked("- a\n  -\n\n      code\n  - > - \n    >\n    > - \n    > - ‸b")
  );
});

// A difference-(2) line right under the words of an item the key names may stay in Dispatch's
// reading of that item's paragraph, or of the setext heading whose underline it absorbs too, where
// Dispatch read it there before the key as the same kind of block, with the same lazy lines after
// it and no other line: a split at the start of those words writes its plain form, also inside a
// quote. A split inside the words moves the line with the item's children, and the line follows
// them into the new item's words, where Dispatch need not read it as an item; a child that has
// words of its own moves as an item and keeps its heading there. The item, its holder and its
// quotes are still compared: where Dispatch reads the split item under another holder, as at the
// start of `C` in a star chain item (above), a form with a blank line is still needed.
for (const [before, after] of [
  ["- ‸A\n  *\n    - C\n      - D", "- \n- ‸A\n  *\n    - C\n      - D"],
  ["* ‸Alpha\n  * \n    * \n      * Bravo", "* \n* ‸Alpha\n  * \n    * \n      * Bravo"],
  ["> - ‸A\n>   *\n>     - C", "> - \n> - ‸A\n>   *\n>     - C"],
  ["- ‸Alpha\n  *\n    - \n      - Bravo", "- \n- ‸Alpha\n  *\n    - \n      - Bravo"],
  ["* Al‸pha\n  * \n    * \n      * Bravo", "* Al\n* ‸pha\n  * \n    * \n      * Bravo"],
  ["- A‸B\n  *\n    - C", "- A\n- ‸B\n  *\n    - C"],
  ["- Gr‸ove\n  *\n    - Leaf", "- Gr\n- ‸ove\n  *\n    - Leaf"],
  ["- Gr‸ove\n  *\n    - \n      - Leaf", "- Gr\n- ‸ove\n  *\n    - \n      - Leaf"],
  [
    "- Al‸pha\n  - Child\n    *\n      - \n        - X",
    "- Al\n- ‸pha\n  - Child\n    *\n      - \n        - X",
  ],
] as const) {
  test(`the newline key keeps the lines Dispatch absorbed before the key: ${JSON.stringify(before)}`, () => {
    const from = marked(before);
    expect(pressedNewline(from.text, from.caret)).toEqual(marked(after));
  });
}

// Check 2 compares the task state of each item the key names and of the item right before one:
// where a difference-(2) `-` under a task's words makes Dispatch read them as a heading, which is
// no task, that line cannot stay absorbed, and the key writes form 3, with a blank line before the
// line, where both readings read the task. A new empty task that a moved `-` underlines keeps the
// plain form, since its box is words until words follow.
for (const [before, after] of [
  ["- [ ] Alpha\n  -\n- [x] Charlie‸", "- [ ] Alpha\n\n  -\n- [x] Charlie\n- [ ] ‸"],
  ["‸- [ ] Alpha\n  -\n- [x] Charlie", "- [ ] \n- [ ] ‸Alpha\n\n  -\n- [x] Charlie"],
  ["-‸ [ ] Alpha\n  -\n- [x] Charlie", "- [ ] \n- [ ] ‸Alpha\n\n  -\n- [x] Charlie"],
  ["- [ ] Alpha\n  -\n‸- [x] Charlie", "- [ ] Alpha\n\n  -\n- [ ] \n- [x] ‸Charlie"],
  ["- [ ] Alpha\n  -\n-‸ [x] Charlie", "- [ ] Alpha\n\n  -\n- [ ] \n- [x] ‸Charlie"],
  ["- [ ] Alpha\n  -\n- [x] ‸Charlie", "- [ ] Alpha\n\n  -\n- [ ] \n- [x] ‸Charlie"],
  ["- [ ] Alpha\n  -\n- [x] Cha‸rlie", "- [ ] Alpha\n\n  -\n- [x] Cha\n- [ ] ‸rlie"],
  ["- [ ] Alpha‸\n  -\n- [x] Charlie", "- [ ] Alpha\n- [ ] ‸\n  -\n- [x] Charlie"],
] as const) {
  test(`the newline key compares the task state Dispatch reads: ${JSON.stringify(before)}`, () => {
    const from = marked(before);
    expect(pressedNewline(from.text, from.caret)).toEqual(marked(after));
  });
}

// The line a split inside the words moves stays in the new item's words only untouched: a plan
// that also rewrites it leaves Dispatch no absorption to keep, so Dispatch must read the moved
// item as an item, and the blank line goes before its run (form 3).
test("the newline contract keeps a moved line in the new item's words only untouched", () => {
  const text = "- Grove\n  *\n    - Leaf";
  const plan: NewlinePlan = {
    caret: 7,
    edits: [
      { end: 4, start: 4, text: "\n- " },
      { end: 11, start: 11, text: " " },
    ],
    intent: { bare: false, box: false, item: 0, kind: "split", lead: 0, start: false, words: 2 },
  };
  expect(applyNewlineEdit(text, checkedNewline(text, plan, 4))).toEqual({
    caret: 7,
    text: "- Gr\n- ove\n\n  * \n    - Leaf",
  });
});

// A difference-(2) empty item that holds a sublist splits, also before another item of its list,
// as the editor's Enter does: the line keeps a new empty item and the item below it keeps the
// sublist. Dispatch's readers read the first line of markers as Alpha's underline, so the blank
// line goes before it, and `Zed` typed at the caret holds Bravo under it.
test("the newline key splits a difference-(2) empty item that holds a sublist before another item", () => {
  const from = marked("- Alpha\n  - ‸\n    - Bravo\n  - Tail");
  const edited = pressedNewline(from.text, from.caret);
  expect(edited).toEqual(marked("- Alpha\n\n  - \n  - ‸\n    - Bravo\n  - Tail"));
  expect(gfmItems(typeZed(edited.text, edited.caret))).toEqual([
    ["Alpha", null, 1, null],
    ["", "Alpha", 2, null],
    ["Zed", "Alpha", 2, null],
    ["Bravo", "Zed", 3, null],
    ["Tail", "Alpha", 2, null],
  ]);
});

/** A plan that splits the item whose marker starts at `item` at the end of its words, which start
 *  at `words`, with `edits` that leave the new item's marker line bare, and leaves the caret at
 *  `caret`. */
function endSplit(
  item: number,
  words: number,
  edits: readonly SourceEdit[],
  caret: number
): NewlinePlan {
  return {
    caret,
    edits,
    intent: { bare: true, box: false, item, kind: "split", lead: 0, start: false, words },
  };
}

// The contract judges a plan by the intent it names, not by whether the box and Dispatch read the
// result alike: a plan that splits `a` writes, also where the new item takes the split item's
// child. A later item that a bare new marker line would take in is R7's refusal, and the key
// changes nothing. A plan that writes a line outside the affected items fails in every form and is
// no refusal R7 names, so the contract throws rather than change nothing.
for (const [name, text, plan, outcome] of [
  [
    "a new empty item",
    "- a\n- b",
    endSplit(0, 2, [{ end: 3, start: 3, text: "\n- " }], 6),
    { caret: 6, text: "- a\n- \n- b" },
  ],
  [
    "the split item's child moved into the new item",
    "- a\n  - b",
    endSplit(0, 2, [{ end: 3, start: 3, text: "\n- " }], 6),
    { caret: 6, text: "- a\n- \n  - b" },
  ],
  [
    "an intentionally transferred internal child's words changed",
    "- a\n  - b",
    endSplit(
      0,
      2,
      [
        { end: 3, start: 3, text: "\n- " },
        { end: 9, start: 8, text: "c" },
      ],
      6
    ),
    "throws",
  ],
  [
    "a later sibling taken into the new item",
    "-  a\n  - b",
    endSplit(0, 3, [{ end: 4, start: 4, text: "\n- " }], 7),
    "unchanged",
  ],
  [
    "a later item's words changed",
    "- a\n- b",
    endSplit(
      0,
      2,
      [
        { end: 3, start: 3, text: "\n- " },
        { end: 7, start: 6, text: "c" },
      ],
      6
    ),
    "throws",
  ],
  [
    "a later item made a heading",
    "- a\n- b",
    endSplit(
      0,
      2,
      [
        { end: 3, start: 3, text: "\n- " },
        { end: 7, start: 6, text: "# b" },
      ],
      6
    ),
    "throws",
  ],
  [
    "an earlier item's words changed",
    "- old\n- a\n- b",
    endSplit(
      6,
      8,
      [
        { end: 5, start: 2, text: "older" },
        { end: 9, start: 9, text: "\n- " },
      ],
      14
    ),
    "throws",
  ],
] as const) {
  test(`the newline contract judges a split plan by its intent: ${name}`, () => {
    if (outcome === "throws") {
      expect(() => checkedNewline(text, plan, 1)).toThrow();
    } else if (outcome === "unchanged") {
      expect(checkedNewline(text, plan, 1)).toEqual({ caret: 1, end: 1, start: 1, text: "" });
    } else {
      expect(applyNewlineEdit(text, checkedNewline(text, plan, 1))).toEqual(outcome);
    }
  });
}

for (const [boundary, text, plan, caret, written] of [
  [
    "the later item was not read alike before the key",
    "+ A\n  +\n  2. \n  3. C",
    {
      caret: 11,
      edits: [
        { end: 8, start: 8, text: "\n" },
        { end: 13, start: 8, text: "  " },
        { end: 14, start: 14, text: "\n" },
      ],
      intent: { blankLines: [8, 14], item: 10, kind: "remove" },
    },
    8,
    { caret: 12, text: "+ A\n\n  +\n\n  \n\n  3. C" },
  ],
  [
    "the agreed later item keeps its words and holder",
    "- A\n  1.\n\n  2. \n  3. C",
    {
      caret: 12,
      edits: [
        { end: 15, start: 10, text: "  " },
        { end: 16, start: 16, text: "\n" },
      ],
      intent: { blankLines: [16], item: 12, kind: "remove" },
    },
    15,
    { caret: 13, text: "- A\n\n  1.\n\n  \n\n  3. C" },
  ],
] as const) {
  test(`the newline contract uses the removal's run form, not an unread-predecessor refusal: ${boundary}`, () => {
    const result = applyNewlineEdit(text, checkedNewline(text, plan, caret));
    expect(result).toEqual(written);
    const typed = typeZed(result.text, result.caret);
    expect(gfmItems(typed)).toEqual([
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["C", "A", 2, null],
    ]);
    expect(blockWords(firstItem(gfmTree(typed)))).toEqual(["A", "list", "Zed", "list"]);
  });
}

// Padding can change without changing either reading, so preservation of outside lines needs a
// byte check as well.
test("the newline contract reports a plan that rewrites a line outside the affected items", () => {
  const plan = endSplit(
    0,
    2,
    [
      { end: 3, start: 3, text: "\n- " },
      { end: 6, start: 6, text: " " },
    ],
    6
  );
  expect(() => checkedNewline("- a\n- b", plan, 1)).toThrow();
});

/** A plan that splits the item whose marker starts at `item` at the start of its words, which
 *  start at `words`, with `edits` that write the marker leading them `lead` columns into its line,
 *  and leaves the caret at `caret`; `bullet` is the bullet the item's list takes, if any. */
function startSplit(
  item: number,
  words: number,
  lead: number,
  edits: readonly SourceEdit[],
  caret: number,
  bullet?: string
): NewlinePlan {
  return {
    caret,
    edits,
    intent: { bare: false, box: false, bullet, item, kind: "split", lead, start: true, words },
  };
}

for (const [boundary, text, written] of [
  [
    "an untouched supplied subtree",
    "- a\n  - - \n  b\n  - - ",
    { caret: 14, text: "- a\n\n  - \n  - - \n  b\n  - - " },
  ],
  [
    "an agreed paragraph after that subtree, which the run under the freed `b` keeps",
    "- a\n  - - \n  b\n  - - \n  b",
    { caret: 14, text: "- a\n\n  - \n  - - \n  b\n\n  - - \n  b" },
  ],
] as const) {
  test(`the newline contract applies check 3's pre-key premise to ${boundary}`, () => {
    const plan: NewlinePlan = {
      caret: 13,
      edits: [{ end: 8, start: 8, text: "\n  - " }],
      intent: {
        bare: false,
        box: false,
        item: 6,
        kind: "split",
        lead: 2,
        start: true,
        words: undefined,
      },
    };
    expect(applyNewlineEdit(text, checkedNewline(text, plan, 4))).toEqual(written);
  });
}

// A split at the start of the innermost item of `- - - ` empties a line of three markers, so the
// items of that item's list may take the other bullet, and only their bullet changes. Check 1
// still holds each list of the text before the key as one list of the result, and no two lists as
// one: a plan that takes the other bullet for the split item but not for Charlie parts their list,
// and one that takes it for every item joins their list to Delta's. A plan that swaps the bullets
// of a line of two markers, which reads as no thematic break, rewrites Charlie's line. The key
// writes none of these, and the full swap where no list is joined passes.
for (const [name, text, plan, written] of [
  [
    "every item of the list swapped",
    "- - - Bravo\n    - Charlie",
    startSplit(
      4,
      6,
      4,
      [
        { end: 5, start: 4, text: "*" },
        { end: 6, start: 6, text: "\n    * " },
        { end: 17, start: 16, text: "*" },
      ],
      13,
      "*"
    ),
    { caret: 13, text: "- - * \n    * Bravo\n    * Charlie" },
  ],
  [
    "Charlie left with its own bullet",
    "- - - Bravo\n    - Charlie",
    startSplit(
      4,
      6,
      4,
      [
        { end: 5, start: 4, text: "*" },
        { end: 6, start: 6, text: "\n    * " },
      ],
      13,
      "*"
    ),
    undefined,
  ],
  [
    "the list joined to Delta's",
    "- - - Bravo\n    - Charlie\n    * Delta",
    startSplit(
      4,
      6,
      4,
      [
        { end: 5, start: 4, text: "*" },
        { end: 6, start: 6, text: "\n    * " },
        { end: 17, start: 16, text: "*" },
      ],
      13,
      "*"
    ),
    undefined,
  ],
  [
    "a swap with no thematic break to avoid",
    "- - Bravo\n  - Charlie",
    startSplit(
      2,
      4,
      2,
      [
        { end: 3, start: 2, text: "*" },
        { end: 4, start: 4, text: "\n  * " },
        { end: 13, start: 12, text: "*" },
      ],
      9
    ),
    undefined,
  ],
] as const) {
  test(`the newline contract judges a bullet swap by the lists it keeps: ${name}`, () => {
    if (written === undefined) {
      expect(() => checkedNewline(text, plan, 6)).toThrow();
    } else {
      expect(applyNewlineEdit(text, checkedNewline(text, plan, 6))).toEqual(written);
    }
  });
}

// Dispatch may keep only the very lines it absorbed before the key, untouched: a split at the start
// of `A` that writes only the new marker keeps `*` in `A`'s paragraph, and at the start of `Alpha`
// keeps Alpha's heading with its underline. One that also rewrites the absorbed line or the
// underline cannot keep them absorbed, so its plain form fails, and form 3 separates the run that
// Dispatch had taken into the split item's words; one that takes out the blank line after them so
// Dispatch absorbs `x` too has no form that passes, and no refusal of R7 covers it.
for (const [name, text, edits, written] of [
  [
    "only the new marker written",
    "- A\n  *\n    - C",
    [{ end: 2, start: 2, text: "\n- " }],
    { caret: 5, text: "- \n- A\n  *\n    - C" },
  ],
  [
    "the absorbed line rewritten",
    "- A\n  *\n    - C",
    [
      { end: 2, start: 2, text: "\n- " },
      { end: 7, start: 7, text: " " },
    ],
    { caret: 5, text: "- \n- A\n\n  * \n    - C" },
  ],
  [
    "a later line absorbed too",
    "- A\n  *\n\n  x",
    [
      { end: 2, start: 2, text: "\n- " },
      { end: 9, start: 8, text: "" },
    ],
    undefined,
  ],
  [
    "only the new marker written before a heading",
    "- Alpha\n  *\n    - \n      - Bravo",
    [{ end: 2, start: 2, text: "\n- " }],
    { caret: 5, text: "- \n- Alpha\n  *\n    - \n      - Bravo" },
  ],
  [
    "the heading's underline rewritten",
    "- Alpha\n  *\n    - \n      - Bravo",
    [
      { end: 2, start: 2, text: "\n- " },
      { end: 18, start: 18, text: " " },
    ],
    { caret: 5, text: "- \n- Alpha\n\n  *\n    -  \n      - Bravo" },
  ],
] as const) {
  test(`the newline contract keeps only the lines Dispatch absorbed before the key: ${name}`, () => {
    const plan = startSplit(0, 2, 0, edits, 5);
    if (written === undefined) {
      expect(() => checkedNewline(text, plan, 2)).toThrow();
    } else {
      expect(applyNewlineEdit(text, checkedNewline(text, plan, 2))).toEqual(written);
    }
  });
}

test("X3: an inline removal refuses when typed words would absorb the following ordered item", () => {
  const text = "- A\n  - 2. \n    3. C";
  const form = "- A\n\n  - \n    3. C";
  expect(gfmItems(form)).toEqual([
    ["A", null, 1, null],
    ["", "A", 2, null],
    ["C", "", 3, null],
  ]);
  expect(gfmItems(typeZed(form, 9))).toEqual([
    ["A", null, 1, null],
    ["Zed\n3. C", "A", 2, null],
  ]);
  expect(pressedNewline(text, 10)).toEqual({ caret: 10, text });
});

test("the newline key separates every transferred run except the empty item's first block", () => {
  const text = "- a\n  - - \n  b\n  - - \n  b\n  - - \n  b";
  const result = pressedNewline(text, 3);
  expect(result).toEqual({
    caret: 6,
    text: "- a\n- \n  - - \n  b\n\n  - - \n  b\n\n  - - \n  b",
  });
  const moved = firstItem(gfmTree(result.text), (item) => blockWords(item).includes("b"));
  expect(blockWords(moved)).toEqual(["list", "b", "list", "b", "list", "b"]);
  const typed = typeZed(result.text, result.caret);
  const kept = firstItem({ children: boxBlocks(typed), type: "root" }, (item) =>
    blockWords(item).includes("Zed")
  );
  expect(blockWords(kept)).toEqual(["Zed", "list", "b", "list", "b", "list", "b"]);
  // Dispatch reads the first chain as the words `-\nb` after Zed, as it read that chain before
  // the key; that chain is a difference-(2) item, which needs no equality.
  const read = firstItem(gfmTree(typed), (item) => blockWords(item).includes("Zed"));
  expect(blockWords(read)).toEqual(["Zed", "list", "b", "list", "b"]);
  expect(blockWords(firstItem(read ?? gfmTree(""), (item) => item !== read))).toEqual(["-\nb"]);
});

test("the newline key separates a run that Dispatch's paragraph carries down to the split", () => {
  const result = pressedNewline("1. A\n   1. \n      1. \n      2. C\n         1. D", 33);
  expect(result).toEqual({
    caret: 60,
    text: "1. A\n\n   1. \n      1. \n      2. C\n\n         1. \n         2. D",
  });
  const items = [
    ["A", null, 1, null],
    ["", "A", 2, null],
    ["", "", 3, null],
    ["C", "", 3, null],
    ["", "C", 4, null],
  ] as const;
  expect(gfmItems(result.text)).toEqual([...items, ["D", "C", 4, null]]);
  expect(gfmItems(typeZed(result.text, result.caret))).toEqual([...items, ["ZedD", "C", 4, null]]);
});

// A run ends where its holder's words stand above it, and a run whose topmost line opens
// Dispatch's paragraph still holds the place that paragraph carries.
for (const [row, before, caret, text, at, items, typed] of [
  [
    "a run under a holder's later words",
    "- A\n  - \n    B\n    - \n    - D",
    22,
    "- A\n\n  - \n    B\n\n    - \n    - \n    - D",
    37,
    [
      ["A", null, 1, null],
      ["B", "A", 2, null],
      ["", "B", 3, null],
      ["", "B", 3, null],
    ],
    [
      ["D", "B", 3, null],
      ["ZedD", "B", 3, null],
    ],
  ],
  [
    "a run on the first line of Dispatch's paragraph",
    "- A\n\t- - \n\t    1. \n\t        2. \n\t          - [ ] \n\t             1. \n\t                - [ ] ",
    68,
    "- A\n\n\t- - \n\t    1. \n\t        2. \n\t          - [ ] \n\n\t             1. \n                 - [ ] ",
    93,
    [
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["", "", 5, null],
      ["[ ]", "", 5, null],
      ["", "[ ]", 6, null],
    ],
    [
      ["[ ]", "[ ]", 6, null],
      ["Zed", "[ ]", 6, false],
    ],
  ],
] as const) {
  test(`the newline key separates each run that holds the place: ${row}`, () => {
    const result = pressedNewline(before, caret);
    expect(result).toEqual({ caret: at, text });
    expect(gfmItems(result.text)).toEqual([...items, typed[0]]);
    expect(gfmItems(typeZed(result.text, result.caret))).toEqual([...items, typed[1]]);
  });
}

// Form 3 also separates a run whose topmost line Dispatch takes, before the key, into one
// paragraph with the block before the split item, the split item's holder or a run's place below
// it, and a run right under a line that a separated run's words took in. So it does where that
// paragraph is the split item's words, at whose end the split moves the run out of them. Dispatch
// then reads each form as the box does, typed words included.
for (const [row, before, caret, text, at, items, typed] of [
  [
    "the block before the split item",
    "- A\n  1.\n  2. C\n\n  3. |",
    23,
    "- A\n\n  1.\n  2. C\n\n  3. |\n  4. ",
    30,
    [
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["C", "A", 2, null],
      ["|", "A", 2, null],
      ["", "A", 2, null],
    ],
    [
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["C", "A", 2, null],
      ["|", "A", 2, null],
      ["Zed", "A", 2, null],
    ],
  ],
  [
    "the split item's holder",
    "1. Alpha\n   1.  \n   2. Zed\n      1. Bravo\n2. Charlie\n",
    27,
    "1. Alpha\n\n   1.  \n   2. Zed\n\n      1. \n      2. Bravo\n2. Charlie\n",
    48,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["Zed", "Alpha", 2, null],
      ["", "Zed", 3, null],
      ["Bravo", "Zed", 3, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["Zed", "Alpha", 2, null],
      ["", "Zed", 3, null],
      ["ZedBravo", "Zed", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "a run below the place",
    "- A\n\t- - \n\t    1. \n\t        2. \n\t          - [ ] \n\t             1. \n\t                - [ ] ",
    32,
    "- A\n\n\t- - \n\t    1. \n\t        2. \n              - [ ] \n\t          - [ ] \n\n\t             1. \n\t                - [ ] ",
    71,
    [
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["", "", 5, null],
      ["[ ]", "", 5, null],
      ["[ ]", "", 5, null],
      ["", "[ ]", 6, null],
      ["[ ]", "", 7, null],
    ],
    [
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["", "", 5, null],
      ["[ ]", "", 5, null],
      ["Zed", "", 5, false],
      ["", "Zed", 6, null],
      ["[ ]", "", 7, null],
    ],
  ],
  [
    "the split item's words, at whose end the split moves the run out of them",
    " + a\n\t*\n      code\n      2.",
    4,
    " + a\n + \n\t*\n      code\n\n      2.",
    8,
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["code", "", 2, null],
      ["", "code", 3, null],
    ],
    [
      ["a", null, 1, null],
      ["Zed\n*\ncode", null, 1, null],
      ["", "Zed\n*\ncode", 2, null],
    ],
  ],
] as const) {
  test(`the newline key separates each run that Dispatch's paragraph joins: ${row}`, () => {
    const result = pressedNewline(before, caret);
    expect(result).toEqual({ caret: at, text });
    expect(gfmItems(result.text)).toEqual(items);
    expect(gfmItems(typeZed(result.text, result.caret))).toEqual(typed);
  });
}

test("the newline key separates a chain that stands under words a separated chain took in", () => {
  const before =
    "- a\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n- Last x";
  const result = pressedNewline(before, 11);
  expect(result).toEqual({
    caret: 27,
    text: "- a\n\n  - - \n    1. \n    2. 1.\n  b\n\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n- Last x",
  });
  // Chains 1, 2 and 4 read as items in both readings; Dispatch reads chain 3 as words, as before.
  expect(gfmItems(result.text).map(([words, , depth]) => [words, depth])).toEqual([
    ["a", 1],
    ["", 2],
    ["", 3],
    ["", 3],
    ["", 3],
    ["", 4],
    ["", 2],
    ["", 3],
    ["", 3],
    ["", 4],
    ["-", 2],
    ["1.\nb", 3],
    ["", 2],
    ["", 3],
    ["", 3],
    ["", 4],
    ["Last x", 1],
  ]);
});

// A run right under the last line of a paragraph that Dispatch took into a separated run's words,
// and that the box reads as a block of its own, is separated too: at the start of chain 2's inner
// item, Dispatch read the next `a a -` paragraph as that item's heading, and chain 3 stands right
// under it, so form 3 puts a blank line before chain 3 as well as before chain 2.
test("the newline key separates a run under a paragraph that a separated chain's words took in", () => {
  const chain = "  - - \n    - -\n  a\n  a\n      -\n";
  const before = `- - a\n${chain}${chain}${chain}- end 8ae57144-c018-4a7c-af0e-454ec738a79b`;
  const after = `- - a\n${chain}\n  - - \n    - \n    - -\n  a\n  a\n      -\n\n${chain}- end 8ae57144-c018-4a7c-af0e-454ec738a79b`;
  for (const caret of [48, 49, 50]) {
    expect(pressedNewline(before, caret)).toEqual({ caret: 58, text: after });
  }
});

test("the newline key separates a run under a line that the split item's own words took in", () => {
  const before = "- a\n  - - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n  1.";
  const result = pressedNewline(before, 36);
  expect(result).toEqual({
    caret: 46,
    text: "- a\n  - - \n  b\n  1.\n  - - \n  b\n\n  1.\n  - \n  - - \n  b\n\n  1.\n  - - \n  b\n  1.",
  });
  // Chain 4 reads as items in Dispatch's reading too, where form 3 alone left it words.
  expect(gfmItems(result.text).slice(-2)).toEqual([
    ["", "a", 2, null],
    ["", "", 3, null],
  ]);
});

// A split at the start of an item's words puts the new empty item above the item's line, and the
// item keeps each later line under the lines that stood above it: no marker there gets a
// backslash, neither one that opens an item's words nor one alone on a paragraph's line.
test("the newline key at the start of an item escapes no marker of the later lines it keeps", () => {
  const chain = "  - - \n    - -\n  a\n  a\n      -\n";
  const before = `- - a\n${chain}${chain}${chain}- end 8ae57144-c018-4a7c-af0e-454ec738a79b`;
  for (const caret of [0, 2]) {
    expect(pressedNewline(before, caret)).toEqual({ caret: 5, text: `- \n${before}` });
  }
});

test("the newline key's run separator keeps a removed inner marker from underlining its parent", () => {
  const result = pressedNewline("- Alpha\n  - Bravo\n    - - \n      - Charlie\n- Delta\n", 25);
  expect(gfmItems(result.text)).toEqual([
    ["Alpha", null, 1, null],
    ["Bravo", "Alpha", 2, null],
    ["", "Bravo", 3, null],
    ["Charlie", "", 4, null],
    ["Delta", null, 1, null],
  ]);
  expect(gfmItems(typeZed(result.text, result.caret))).toEqual([
    ["Alpha", null, 1, null],
    ["Bravo", "Alpha", 2, null],
    ["Zed", "Bravo", 3, null],
    ["Charlie", "Zed", 4, null],
    ["Delta", null, 1, null],
  ]);
});
