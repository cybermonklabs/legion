/**
 * The newline key on a list item's line, as the Proof editor's Enter acts there: at the end of
 * the line, inside its words and at their start; the block syntax it escapes in the words it puts
 * first in the new item and in the line it leaves; the backslash it keeps at a paragraph's end;
 * where it stays the browser's, a heading, a quote, code and a table's row inside an item among
 * those places; after item 999999999; a list written with it and Tab; its one native command; and
 * a box that takes no typing. The key's other cases are in the `textarea-list-newline-*.test.ts`
 * suites.
 */

import { expect, test } from "bun:test";
import { fromMarkdown } from "mdast-util-from-markdown";

import {
  blockValues,
  blockWords,
  codeValues,
  gfmItems,
  markdownItems,
  paragraphWords,
} from "../../__tests__/markdown-list-items";
import {
  applyListKey,
  COMMAND_ENGINES,
  expectMarked,
  itemDepth,
  itemRuns,
  listBlocks,
  markedBox,
  pressNewline,
  type Run,
  standInExecCommand,
  typeZed,
} from "./textarea-list-fixture";
import { listenListTyping, textareaListNewline } from "./textarea-list-keys";
import { listNewlineEdit } from "./textarea-list-newline";
import { TABLES } from "./textarea-list-reading";

/** The text after the newline key with the caret at `caret`, or undefined where the key is the
 *  browser's own newline. */
function applyNewline(text: string, caret = text.length): string | undefined {
  return pressNewline(text, caret)?.text;
}

// The newline key changes nothing where its own text would take a later block from outside the
// split item, or where words typed at the caret it leaves would change a later block that its text
// kept. Only a paragraph that its text already leaves in the caret's item, and that the typed
// words begin, may join them. So it refuses where code gains a leading space from a kept blank,
// an HTML block gains an indent, the typed paragraph swallows code, a list item or a paragraph
// from outside the item, or a later line underlines the typed words as a heading. Where it moves,
// every code and HTML value stays as the key wrote it.
for (const [id, before, caret, after, placed] of [
  ["W-lazy-sibling", "-  a\n  b\n  - kid", 4, "-  a\n  b\n  - kid", 4],
  ["W-lazy-sibling-3", "-  a\n   b\n  - kid", 4, "-  a\n   b\n  - kid", 4],
  ["W-lazy-code", "-    a\n    b\n\n    code", 6, "-    a\n    b\n\n    code", 6],
  ["W-lazy-moves", "-    a\n    b", 6, "-    a\n- \n  b", 9],
  ["W-one-space-child-moves", "- a\n  b\n  - kid", 3, "- a\n- \n  b\n  - kid", 6],
  // Despite its case ID, this row refuses: words typed in the new item would turn the code
  // outside it into the new item's paragraph.
  ["E-end-code-moves", "-    a\n    b\n\n    code", 12, "-    a\n    b\n\n    code", 12],
  ["B-blank-split", "- a b", 3, "- a\n-  b", 6],
  ["B-blank-split-later", "- a b\n  c", 3, "- a\n-  b\n   c", 6],
  ["B-blank-split-paragraph", "- a b\n\n  para", 3, "- a\n-  b\n\n   para", 6],
  ["B-blank-split-fence", "- a b\n\n  ```\n  x\n  ```", 3, "- a\n-  b\n\n   ```\n   x\n   ```", 6],
  ["B-blank-split-quote", "- a b\n\n  > q", 3, "- a\n-  b\n\n   > q", 6],
  ["B-blank-split-code", "- a b\n\n      code", 3, "- a b\n\n      code", 3],
  [
    "B-blank-split-html",
    "- a b\n\n  <div>\n  x\n  </div>",
    3,
    "- a b\n\n  <div>\n  x\n  </div>",
    3,
  ],
  ["B-blank-split-numbered-code", "1. a b\n\n       code", 4, "1. a b\n\n       code", 4],
  ["X-heading", "- a\n\n  ===", 3, "- a\n\n  ===", 3],
  ["X-code", "- a\n\n      code", 3, "- a\n\n      code", 3],
  ["X-para-control", "- a\n\n  b", 3, "- a\n\n- \n  b", 7],
  ["Y-heading", "-    a\n    ===", 6, "-    a\n    ===", 6],
  ["Y-code", "-    a\n\n          code", 6, "-    a\n\n          code", 6],
  ["Y-code2", "-    a\n    b\n\n          code", 6, "-    a\n- \n  b\n\n       code", 9],
  ["Y-underline", "-    a\n    -", 6, "-    a\n- \n  \\-", 9],
  ["Y-ordered2", "-    a\n    2. kid", 6, "-    a\n- \n  2\\. kid", 9],
  ["Q-quote-control", "- a\n  > b", 3, "- a\n- \n  > b", 6],
  ["Q-quote-blank-control", "- a\n\n  > b", 3, "- a\n\n- \n  > b", 7],
  ["B-blank-split-more", "- a b\n\n  more", 3, "- a\n-  b\n\n   more", 6],
  ["P-lift-para", "- P\n  - B\n  -\npara", 13, "- P\n  - B\n  -\npara", 13],
  ["P-lift-para-indented", "- P\n  - B\n  -\n  para", 13, "- P\n  - B\n  -\n  para", 13],
  ["padded-tab-code", "-\tb\n\n\t    \tcode", 3, "-\tb\n\n\t    \tcode", 3],
  [
    "nested-tab-code",
    "- z\n- a\n  - -\tb\n\n\t\t    code",
    15,
    "- z\n- a\n  - -\tb\n\n\t\t    code",
    15,
  ],
  ["marker-line-code", "- One\n\n      - \n- Two", 5, "- One\n\n      - \n- Two", 5],
  [
    "join-after-code-mid-word-control",
    "- a\n\n      code\n  1) b c",
    23,
    "- a\n\n      code\n  1) b \n  2) c",
    29,
  ],
] as const) {
  test(`${id}: the newline key keeps the expected text and caret, and typing keeps code and HTML values`, () => {
    expect(pressNewline(before, caret)).toEqual({ caret: placed, text: after });
    expect(blockValues(typeZed(after, placed))).toEqual(blockValues(after));
  });
}

// A fence that the item leaves open holds the text's last line of only blanks, which the item's
// content column takes in full, though micromark ends the code before it. Past the new item's
// content column that line's blanks would be code, so the line moves with the fence.
test("the newline key moves the last blank line of an unclosed fence with the code", () => {
  const before = "\n-  b\n   ```\n   x\n   ";
  const after = "\n-  b\n- \n  ```\n  x\n  ";
  expect(pressNewline(before, 5)).toEqual({ caret: 8, text: after });
  expect(codeValues(after)).toEqual(codeValues(before));
});

for (const [id, before, caret] of [
  ["J-begin-in-item", "- a\n\n      code\n  1) b", 21],
  ["J-begin-top", "    code\n1) b", 12],
  ["K-code-bullet", "- a\n\n      code\n  - b", 20],
  ["K-code-top-blank", "    code\n\n1) b", 13],
  ["K-code-quote", "> - a\n>\n>       code\n>   - b", 27],
  ["code-bullet-top", "    code\n- b", 11],
  ["code-bullet-top-blank", "    code\n\n- b", 12],
  ["K-code-bullet-blank", "- a\n\n      code\n\n  - b", 21],
  ["code-ordered-blank", "- a\n\n      code\n\n  1) b", 22],
  ["code-quote-ordered", "> - a\n>\n>       code\n>   1) b", 28],
  ["code-quote-blank", "> - a\n>\n>       code\n>\n>   - b", 29],
  ["K-code-deeper", "- x\n  - a\n\n        code\n    - b", 30],
  ["code-deeper-ordered-blank", "- a\n  - c\n\n        code\n\n    1) b", 32],
  // A quote that opens on the item's own line, in another item or not, leaves the code open there.
  ["Q-code-same-line", "    code\n- > - b", 15],
  ["Q-code-same-line-nested", "    code\n- > > - b", 17],
  ["Q-code-top-same-line", "    code\n> - b", 13],
] as const) {
  test(`${id}: the newline key refuses an empty item that indented code keeps as words`, () => {
    expect(pressNewline(before, caret)).toEqual({ caret, text: before });
  });
}

for (const [id, before, caret, after, placed] of [
  [
    "K-fence-bullet",
    "- a\n\n  ```\n  code\n  ```\n  - b",
    28,
    "- a\n\n  ```\n  code\n  ```\n  - \n  - b",
    33,
  ],
  ["E-list-end", "    code\n1) a", 13, "    code\n1) a\n2) ", 17],
  ["E-list-start", "    code\n1) a\n2) b", 17, "    code\n1) a\n2) \n3) b", 21],
  ["E-quote-earlier", "    code\n>\n> - b", 15, "    code\n>\n> - \n> - b", 20],
  ["E-heading-quote", "    code\n> # x\n> - b", 19, "    code\n> # x\n> - \n> - b", 24],
  ["code-after-list", "1.\n\n    code\n2. b", 16, "1.\n\n    code\n2. \n3. b", 20],
  ["code-after-heading-quote", "> # x\n    code\n- b", 17, "> # x\n    code\n- \n- b", 20],
  [
    "code-task-box-boundary",
    "- a\n\n      code\n  - [x] b",
    24,
    "- a\n\n      code\n  - [ ] \n  - [x] b",
    33,
  ],
] as const) {
  test(`${id}: the newline key acts where earlier code does not hide the empty item`, () => {
    expect(pressNewline(before, caret)).toEqual({ caret: placed, text: after });
  });
}

// A quote that opened on an earlier line ended the code before the item's line, so the empty item
// the key leaves and `b` read as two items of the quote's list, and the code stays as it was.
for (const [id, before, caret, after, placed, items] of [
  [
    "Q-code-earlier-line",
    "    code\n- >\n  > - b",
    19,
    "    code\n- >\n  > - \n  > - b",
    26,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
  ],
] as const) {
  test(`${id}: the newline key keeps the code and leaves an empty item that reads as one`, () => {
    const made = pressNewline(before, caret);
    expect(made).toEqual({ caret: placed, text: after });
    if (made === undefined) throw new Error("The newline key was not taken");
    expect(gfmItems(made.text)).toEqual(items);
    expect(codeValues(made.text)).toEqual(["code"]);
  });
}

for (const [id, before, caret, after, placed, first, items] of [
  [
    "E-code-after-list",
    "-    a\n\n    code\n\n1) b",
    21,
    "-    a\n\n    code\n\n1) \n2) b",
    25,
    "list",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["b", null, 1, null],
    ],
  ],
  [
    "E-heading-quote-code",
    "> # x\n    code\n\n1) b",
    19,
    "> # x\n    code\n\n1) \n2) b",
    23,
    "blockquote",
    [
      ["", null, 1, null],
      ["b", null, 1, null],
    ],
  ],
] as const) {
  test(`${id}: the newline key keeps top-level code and writes the intended ordered items`, () => {
    const made = pressNewline(before, caret);
    expect(made).toEqual({ caret: placed, text: after });
    if (made === undefined) throw new Error("The newline key was not taken");
    expect(fromMarkdown(made.text, TABLES).children).toMatchObject([
      { type: first },
      { type: "code", value: "code" },
      { ordered: true, start: 1, type: "list" },
    ]);
    expect(gfmItems(made.text)).toEqual(items);
    expect(codeValues(made.text)).toEqual(["code"]);
  });
}

// Words typed after the key join only the paragraph its text left at the caret in the new item:
// `b`, which the key made the new item's first paragraph, or the split's own ` b`, after which
// `more` stays the new item's later paragraph.
for (const [before, caret, items] of [
  ["- a\n\n  b", 3, [["a"], ["Zed\nb"]]],
  ["- a b\n\n  more", 3, [["a"], ["Zed b", "more"]]],
] as const) {
  test(`words typed after the newline key join only the new item's own paragraph: ${JSON.stringify(before)}`, () => {
    const made = pressNewline(before, caret);
    if (made === undefined) throw new Error("The newline key was not taken");
    expect(listBlocks(typeZed(made.text, made.caret), "a")).toEqual(items);
  });
}

for (const [before, caret, after, placed] of [
  ["- z\n- a\n  -\t", 7, "- z\n- a\n- \n  -\t", 10],
  ["- z\n- a\n  >\t", 7, "- z\n- a\n- \n  >\t", 10],
  ["9. a\n   -\t\n- tail", 4, "9. a\n10. \n    - \n- tail", 9],
] as const) {
  test(`the newline key writes empty marker padding only on shifted lines: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, caret)).toEqual({ caret: placed, text: after });
  });
}

// R2 writes the columns after each quote's `>` on a line the key writes as spaces of their width,
// so the new marker line holds no tab copied from the split item's line, which keeps its own: at
// the start of the words the line the key writes is the new empty item's, above it, also inside
// two quotes. Right under a paragraph's line, where the empty marker would be more of its words, a
// blank line goes before the new marker line.
for (const [before, caret, after, placed] of [
  [">\t- z\n>\t- b", 5, ">\t- z\n>   - \n>\t- b", 12],
  [
    "> - Alpha\n> \t- Bravo\n> \t\t- Charlie\n> - Delta",
    20,
    "> - Alpha\n> \t- Bravo\n>   - \n> \t\t- Charlie\n> - Delta",
    27,
  ],
  [
    "> - Alpha\n> \t- Bravo\n> \t\t- Charlie\n> - Delta",
    17,
    "> - Alpha\n> \t- Br\n>   - avo\n> \t\t- Charlie\n> - Delta",
    24,
  ],
  [">\t1. z\n>\t   1. b", 16, ">\t1. z\n>\t   1. b\n>      2. ", 27],
  [">\t- z\n>\t- b", 0, ">   - \n>\t- z\n>\t- b", 11],
  [">\t1. z\n>\t2. b", 0, ">   1. \n>\t2. z\n>\t2. b", 13],
  [">\t- [ ] z\n>\t- [ ] b", 0, ">   - [ ] \n>\t- [ ] z\n>\t- [ ] b", 19],
  [">\t>\t- b", 4, ">   >   - \n>\t>\t- b", 17],
  [">\t>\t- a", 0, ">   >   - \n>\t>\t- a", 17],
  ["para\n>\t>\t- b", 9, "para\n\n>   >   - \n>\t>\t- b", 23],
  [
    "> - Alpha\n> \t- Bravo\n> \t\t- Charlie\n> - Delta",
    10,
    "> - Alpha\n>\n>   - \n> \t- Bravo\n> \t\t- Charlie\n> - Delta",
    24,
  ],
] as const) {
  test(`the newline key writes the columns after a quote's marker on its new marker line as spaces: ${JSON.stringify(before)} at ${caret}`, () => {
    expect(pressNewline(before, caret)).toEqual({ caret: placed, text: after });
  });
}

// The new marker line's indent before its first marker is written as spaces to the same column,
// by CommonMark's tab stops, never a tab copied from the split item's line; a line the key does
// not move keeps its tabs, and so does the split item's own line at the start of its words, under
// the new empty item's line.
for (const [before, caret, after, placed] of [
  ["- a\n- b\n  \t- c", 14, "- a\n- b\n  \t- c\n    - ", 21],
  ["- a\n- b\n  \t- c", 8, "- a\n- b\n\n    - \n  \t- c", 21],
  [
    "- x\n\n  9. a\n\t  - c\n\t\t  - d\n\n\t\t    ```\n\t\t    x\n\t\t    ```",
    18,
    "- x\n\n  9. a\n\t  - c\n      - \n\t\t  - d\n\n\t\t    ```\n\t\t    x\n\t\t    ```",
    27,
  ],
  [
    "- Alpha\n\t- Bravo\n\t\t- Charlie\n- Delta",
    16,
    "- Alpha\n\t- Bravo\n    - \n\t\t- Charlie\n- Delta",
    23,
  ],
  [
    "- Alpha\n\t- Bravo\n\t\t- Charlie\n- Delta",
    13,
    "- Alpha\n\t- Br\n    - avo\n\t\t- Charlie\n- Delta",
    20,
  ],
  [
    "1. Alpha\n\t1. Bravo\n\t\t1. Charlie\n2. Delta",
    19,
    "1. Alpha\n\t1. Bravo\n\n        1. \n\t\t2. Charlie\n2. Delta",
    37,
  ],
  [
    "- [ ] Alpha\n\t- [x] Bravo\n\t\t- [ ] Charlie\n- [x] Delta",
    25,
    "- [ ] Alpha\n\t- [x] Bravo\n        - [ ] \n\t\t- [ ] Charlie\n- [x] Delta",
    48,
  ],
] as const) {
  test(`the newline key writes the indent of its new marker line as spaces: ${JSON.stringify(before)} at ${caret}`, () => {
    expect(pressNewline(before, caret)).toEqual({ caret: placed, text: after });
  });
}

// At the start of the item's words, the split item's own line keeps its bytes, its tabs among
// them, but for a number that counts on, and the new empty item's line above it is its indent as
// spaces, its marker, one space, and for a task an unchecked box and one space; so is the line
// above a kept task box, before later content or before the item's words on the next line.
for (const [before, caret, after, placed] of [
  ["1.\tAlpha", 0, "1. \n2.\tAlpha", 7],
  ["9.\tAlpha", 0, "9. \n10.\tAlpha", 8],
  ["-\t[ ] b\n\n\t    code", 0, "- [ ] \n-\t[ ] b\n\n\t    code", 13],
  ["- z\n\t- [ ]\n\t  more", 4, "- z\n    - [ ] \n\t- [ ]\n\t  more", 25],
  ["- z\n\t- [x]\n\n\t  more", 4, "- z\n    - [ ] \n\t- [x] \n\n\t  more", 22],
] as const) {
  test(`the newline key keeps the split item's own line under the new empty item: ${JSON.stringify(before)} at ${caret}`, () => {
    expect(pressNewline(before, caret)).toEqual({ caret: placed, text: after });
  });
}

for (const hardBreak of ["", "\\", "  "]) {
  test(`an end-split link refusal keeps its preparatory join unapplied: ${JSON.stringify(hardBreak)}`, () => {
    const before = `-  [a${hardBreak}\n  ](https://x.y)\n  - kid`;
    const caret = before.indexOf("\n");
    expect(pressNewline(before, caret)).toEqual({ caret, text: before });
  });
}

for (const [id, before, caret, after, placed, items] of [
  [
    "V-bullet",
    "-  a\n  - kid",
    4,
    "-  a\n  - kid",
    4,
    [
      ["a", null, 1, null],
      ["kid", null, 1, null],
    ],
  ],
  [
    "V-bullet-after-child",
    "-  a\n   - inner\n  - kid",
    4,
    "-  a\n   - inner\n  - kid",
    4,
    [
      ["a", null, 1, null],
      ["inner", "a", 2, null],
      ["kid", null, 1, null],
    ],
  ],
  [
    "V-ord3",
    "1.  a\n   - kid",
    5,
    "1.  a\n   - kid",
    5,
    [
      ["a", null, 1, null],
      ["kid", null, 1, null],
    ],
  ],
  [
    "V-ord3-sibling",
    "1.  a\n   2. kid",
    5,
    "1.  a\n   2. kid",
    5,
    [
      ["a", null, 1, null],
      ["kid", null, 1, null],
    ],
  ],
  [
    "V-ord2-moves",
    "1.  a\n  - kid",
    5,
    "1.  a\n2. \n  - kid",
    9,
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["kid", null, 1, null],
    ],
  ],
  [
    "V-child-moves",
    "- a\n  - kid",
    3,
    "- a\n- \n  - kid",
    6,
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["kid", "", 2, null],
    ],
  ],
  [
    "V-inside-child-moves",
    "-  a\n   - inner",
    4,
    "-  a\n- \n  - inner",
    7,
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["inner", "", 2, null],
    ],
  ],
  [
    "V-no-later",
    "-  a",
    4,
    "-  a\n- ",
    7,
    [
      ["a", null, 1, null],
      ["", null, 1, null],
    ],
  ],
  // The new empty item stays in the outer item past a quote with no blank after its `>`, and so
  // does a lazy line of the split words that the new item takes, which gets the line's quotes.
  [
    "Q-nospace-end",
    ">- > - b",
    8,
    ">- > - b\n>   > - ",
    17,
    [
      ["", null, 1, null],
      ["b", "", 2, null],
      ["", "", 2, null],
    ],
  ],
  [
    "Q-nospace-lazy",
    ">- > - a\nlazy",
    8,
    ">- > - a\n>   > - \n>   >   lazy",
    17,
    [
      ["", null, 1, null],
      ["a", "", 2, null],
      ["lazy", "", 2, null],
    ],
  ],
] as const) {
  test(`${id}: an empty new item preserves originally outside blocks only`, () => {
    const made = pressNewline(before, caret);
    expect(made).toEqual({ caret: placed, text: after });
    if (made === undefined) throw new Error("The newline key was not taken");
    expect(gfmItems(made.text)).toEqual(items);
  });
}

for (const [id, before, caret, after, placed, items] of [
  [
    "P-code",
    "-    ab\n\n    code",
    6,
    "-    a\n-    b\n\n    code",
    12,
    [
      ["a", null, 1, null],
      ["b", null, 1, null],
    ],
  ],
  [
    "P-sibling",
    "-  ab\n  - kid",
    4,
    "-  a\n-  b\n  - kid",
    8,
    [
      ["a", null, 1, null],
      ["b", null, 1, null],
      ["kid", null, 1, null],
    ],
  ],
  [
    "P-lazy-dash",
    "-    ab\n    - kid",
    6,
    "-    a\n-    b\n    - kid",
    12,
    [
      ["a", null, 1, null],
      ["b\n- kid", null, 1, null],
    ],
  ],
  [
    "P-lazy-quote",
    "-    ab\n    > kid",
    6,
    "-    a\n-    b\n    > kid",
    12,
    [
      ["a", null, 1, null],
      ["b\n> kid", null, 1, null],
    ],
  ],
  [
    "P-digit",
    "9.   ab\n\n    code",
    6,
    "9.   a\n10.  b\n\n    code",
    12,
    [
      ["a", null, 1, null],
      ["b", null, 1, null],
    ],
  ],
  [
    "P-quoted",
    "> -    ab\n>\n>     code",
    8,
    "> -    a\n> -    b\n>\n>     code",
    16,
    [
      ["a", null, 1, null],
      ["b", null, 1, null],
    ],
  ],
  [
    "P-tab",
    "-\t ab\n\n    code",
    4,
    "-\t a\n-    b\n\n    code",
    10,
    [
      ["a", null, 1, null],
      ["b", null, 1, null],
    ],
  ],
] as const) {
  test(`${id}: a word split keeps the reader's content column and outside readings`, () => {
    const made = pressNewline(before, caret);
    expect(made).toEqual({ caret: placed, text: after });
    if (made === undefined) throw new Error("The newline key was not taken");
    expect(gfmItems(made.text)).toEqual(items);
    expect(codeValues(made.text)).toEqual(codeValues(before));
    if (before.includes("code")) {
      const root = fromMarkdown(made.text);
      const blocks =
        root.children[0]?.type === "blockquote" ? root.children[0].children : root.children;
      expect(blocks.at(-1)?.type).toBe("code");
    }
  });
}

for (const [prefix, indent, boundaries] of [
  [
    "",
    "   ",
    [
      [0, "x ", " y"],
      [1, "x ", " y"],
      [2, "x ", " y"],
      [3, "x  ", "y"],
    ],
  ],
  [
    "",
    "  \t",
    [
      [0, "x ", "\ty"],
      [1, "x ", "\ty"],
      [2, "x ", "\ty"],
      [3, "x \t", "y"],
    ],
  ],
  [
    "",
    "\t ",
    [
      [0, "x   ", " y"],
      [1, "x   ", " y"],
      [2, "x    ", "y"],
    ],
  ],
  [
    "> ",
    ">    ",
    [
      [0, "x ", " y"],
      [1, "x ", " y"],
      [2, "x ", " y"],
      [3, "x ", " y"],
      [4, "x ", " y"],
      [5, "x  ", "y"],
    ],
  ],
] as const) {
  for (const [at, left, right] of boundaries) {
    test(`a code split keeps both blank halves without a fence: ${JSON.stringify([prefix, indent, at])}`, () => {
      const head = `${prefix}- a \`\`\`x\n`;
      const before = `${head}${indent}y\`\`\` z`;
      const after = `${prefix}- a \`\`\`${left}\`\`\`\n${prefix}- \`\`\`${right}\`\`\` z`;
      const made = pressNewline(before, head.length + at);
      expect(made?.text).toBe(after);
      if (made === undefined) throw new Error("The newline key was not taken");
      expect(codeValues(made.text)).toEqual([]);
      expect(itemRuns(made.text)).toEqual([
        [
          null,
          [
            ["a ", ""],
            [left, "inlineCode"],
          ],
        ],
        [
          null,
          [
            [right, "inlineCode"],
            [" z", ""],
          ],
        ],
      ]);
    });
  }
}

// The newline key at the end of a list item's line starts the next item of the same list, with
// the same indent and kind of marker: a number counts on, and a task, checked or not, is followed
// by an empty box. An item's later lines stay after the new item, where they were unless the
// number grows wider or they are lazy (`textarea-list-newline-sublist.test.ts`). Where an item's
// marker follows another's on one line, the words are the inner item's, and the new item is the
// next of the inner item's list. Where lines of markers alone stand right under the words the new
// item takes, a blank line goes before each, so both readings read them as empty items (form 3).
for (const [before, caret, after] of [
  ["- One", 5, "- One\n- "],
  ["* One", 5, "* One\n* "],
  ["+ One", 5, "+ One\n+ "],
  ["-   One", 7, "-   One\n- "],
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
  ["- - Bravo", 9, "- - Bravo\n  - "],
  ["1. - Bravo", 10, "1. - Bravo\n   - "],
  ["- 1. Bravo", 10, "- 1. Bravo\n  2. "],
  [
    "   - a\n    -\n      - - \n      b\n      - - \n      b\n      - - \n      b\n      - - \n      b\n- Last x",
    6,
    "   - a\n   - \n     \\-\n\n      - - \n      b\n\n      - - \n      b\n\n      - - \n      b\n\n      - - \n      b\n- Last x",
  ],
  [
    "   - a\n    -\n      - - \n      b\n      - - \n      b\n      - - \n      b\n      - - \n      b\n- Last x",
    7,
    "   - a\n   - \\-\n\n      - - \n      b\n\n      - - \n      b\n\n      - - \n      b\n\n      - - \n      b\n- Last x",
  ],
] as const) {
  test(`the newline key continues the list: ${JSON.stringify(before)} at ${caret}`, () => {
    expect(applyNewline(before, caret)).toBe(after);
  });
}

// CommonMark's structural blanks are spaces and tabs. A Unicode space remains words on either
// side of the caret, even when it alone ends the line or stands on a later lazy line.
// Inside an item's words the newline key splits the item there, as the editor's Enter does: the
// next item of the same list, with the same indent and kind of marker, takes the rest of the line
// and the item's later lines. A number counts on, a wider one moving the later lines at the
// content column with it, and after a task's words the new item gets an empty box. The lines the
// item reads lazily go on with the moved words and stay. The caret ends at the start of the moved
// words, so the words typed next go before them in the new item. Where markers share a line, the
// words are the innermost item's, and that item splits, inside the items whose markers come
// before its own: the new item's line gets their width in spaces.
for (const [before, at, after, caret, items, typed] of [
  [
    "- Alpha\n- Bravo",
    12,
    "- Alpha\n- Br\n- avo",
    15,
    [
      ["Alpha", null, 1, null],
      ["Br", null, 1, null],
      ["avo", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Br", null, 1, null],
      ["Zedavo", null, 1, null],
    ],
  ],
  [
    "1. One\n2. Bravo",
    12,
    "1. One\n2. Br\n3. avo",
    16,
    [
      ["One", null, 1, null],
      ["Br", null, 1, null],
      ["avo", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Br", null, 1, null],
      ["Zedavo", null, 1, null],
    ],
  ],
  [
    "- [x] Bravo",
    8,
    "- [x] Br\n- [ ] avo",
    15,
    [
      ["Br", null, 1, true],
      ["avo", null, 1, false],
    ],
    [
      ["Br", null, 1, true],
      ["Zedavo", null, 1, false],
    ],
  ],
  [
    "9. Nine",
    5,
    "9. Ni\n10. ne",
    10,
    [
      ["Ni", null, 1, null],
      ["ne", null, 1, null],
    ],
    [
      ["Ni", null, 1, null],
      ["Zedne", null, 1, null],
    ],
  ],
  [
    "- One",
    3,
    "- O\n- ne",
    6,
    [
      ["O", null, 1, null],
      ["ne", null, 1, null],
    ],
    [
      ["O", null, 1, null],
      ["Zedne", null, 1, null],
    ],
  ],
  ...(["\u00a0", "\u3000"] as const).flatMap(
    (space) =>
      [
        [
          `- A${space}B`,
          4,
          `- A${space}\n- B`,
          7,
          [
            [`A${space}`, null, 1, null],
            ["B", null, 1, null],
          ],
          [
            [`A${space}`, null, 1, null],
            ["ZedB", null, 1, null],
          ],
        ],
        [
          `- A${space}B`,
          3,
          `- A\n- ${space}B`,
          6,
          [
            ["A", null, 1, null],
            [`${space}B`, null, 1, null],
          ],
          [
            ["A", null, 1, null],
            [`Zed${space}B`, null, 1, null],
          ],
        ],
        [
          `- A${space}`,
          3,
          `- A\n- ${space}`,
          6,
          [
            ["A", null, 1, null],
            [space, null, 1, null],
          ],
          [
            ["A", null, 1, null],
            [`Zed${space}`, null, 1, null],
          ],
        ],
      ] as const
  ),
  ...(["\u00a0", "\u3000"] as const).map(
    (space) =>
      [
        `- A\n${space}\nlazy`,
        3,
        `- A\n- \n  ${space}\n  lazy`,
        6,
        [
          ["A", null, 1, null],
          [`${space}\nlazy`, null, 1, null],
        ],
        [
          ["A", null, 1, null],
          [`Zed\n${space}\nlazy`, null, 1, null],
        ],
      ] as const
  ),
  [
    "9. Nine\n   1. Child",
    5,
    "9. Ni\n10. ne\n    1. Child",
    10,
    [
      ["Ni", null, 1, null],
      ["ne", null, 1, null],
      ["Child", "ne", 2, null],
    ],
    [
      ["Ni", null, 1, null],
      ["Zedne", null, 1, null],
      ["Child", "Zedne", 2, null],
    ],
  ],
  [
    "- One\nlazy",
    3,
    "- O\n- ne\nlazy",
    6,
    [
      ["O", null, 1, null],
      ["ne\nlazy", null, 1, null],
    ],
    [
      ["O", null, 1, null],
      ["Zedne\nlazy", null, 1, null],
    ],
  ],
  [
    "- - Bravo",
    6,
    "- - Br\n  - avo",
    11,
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["avo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["Zedavo", "", 2, null],
    ],
  ],
  [
    "1. - Bravo",
    7,
    "1. - Br\n   - avo",
    13,
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["avo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["Zedavo", "", 2, null],
    ],
  ],
  [
    "- 1. Bravo",
    7,
    "- 1. Br\n  2. avo",
    13,
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["avo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["Zedavo", "", 2, null],
    ],
  ],
] as const) {
  test(`the newline key splits an item inside its words: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

/** Items as `itemRuns` reads them where each holds its words as one run with no mark. */
function plainItems(...words: readonly string[]) {
  return words.map((each) => [null, [[each, ""]]] as const);
}

/** Each list item's runs as GFM reads them (`itemRuns`), in document order, with a code span's
 *  line endings read as the spaces CommonMark reads them as. */
function runsRead(markdown: string): readonly (readonly Run[])[] {
  return itemRuns(markdown).map(([, runs]) =>
    runs.map(
      ([words, marks]) =>
        [marks.includes("inlineCode") ? words.replace(/\r?\n/g, " ") : words, marks] as const
    )
  );
}

/** Expects the newline key, which turned `before` into `after`, to have split one item into two
 *  that hold its words (`runsRead`): the items before it as they were, then the item that keeps
 *  the start of its words and the new item that takes their end, with nothing between the two
 *  but the whitespace CommonMark drops at the split, a line break or the blanks around it. Inside
 *  a code span that whitespace is code, so the two items' code spans hold the code GFM read in
 *  the item before the key, in order, no more and no less: where the split falls inside one, its
 *  two parts join to exactly its code. */
function expectWordsKept(before: string, after: string): void {
  const held = runsRead(before);
  const split = runsRead(after);
  expect(split).toHaveLength(held.length + 1);
  let index = 0;
  while (index < held.length - 1 && Bun.deepEquals(held[index], split[index])) index++;
  const [first, second] = [split[index], split[index + 1]];
  const words = (runs: readonly Run[]) => runs.map(([each]) => each).join("");
  const literal = (each: string) => each.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const joined = `^${literal(words(first))}[ \\t\\n]*${literal(words(second))}$`;
  expect(words(held[index])).toMatch(new RegExp(joined));
  const code = (runs: readonly Run[]) => runs.filter(([, marks]) => marks.includes("inlineCode"));
  const parts: Run[] = [...code(first), ...code(second)];
  // A code span the split falls inside reads as one span before the key and two after it, the
  // last of the item before the split and the first of the new item.
  const at = code(first).length - 1;
  if (at >= 0 && code(held[index]).length < parts.length) {
    parts.splice(at, 2, [`${parts[at][0]}${parts[at + 1][0]}`, parts[at][1]]);
  }
  expect(code(held[index])).toEqual(parts);
}

/** A node of GFM's tree as far as `itemBlocks` reads it: a heading's depth too. */
interface BlockNode {
  readonly type: string;
  readonly value?: string;
  readonly depth?: number;
  readonly children?: readonly BlockNode[];
}

/** The blocks GFM reads in each list item of `markdown`, its tables included, in document order:
 *  a paragraph as its words, a heading as its depth and its words, a quote as the words of its
 *  paragraphs, and any other block as its type. */
function itemBlocks(markdown: string): readonly (readonly string[])[] {
  const items: string[][] = [];
  const block = (node: BlockNode) => {
    if (node.type === "paragraph") return paragraphWords(node);
    if (node.type === "heading") return `heading ${node.depth}: ${paragraphWords(node)}`;
    if (node.type === "blockquote") return `quote: ${blockWords(node).join(" / ")}`;
    return node.type;
  };
  const walk = (node: BlockNode) => {
    if (node.type === "listItem") items.push((node.children ?? []).map(block));
    for (const child of node.children ?? []) walk(child);
  };
  walk(fromMarkdown(markdown, TABLES));
  return items;
}

// The words the newline key puts first in the new item's content were words where they stood, and
// stay words there, as the editor holds them: where GFM would read block syntax at that place, a
// backslash escapes their first character, or a number's `.` or `)`, as the editor's writer
// escapes the start of a paragraph's line. That syntax is a bullet, a number's `.` or `)`, or a
// run of one to six `#`, each followed by a space, a tab or the line's end, which open a list or
// a heading; a `>`, which opens a quote; a thematic break, which can take in the new marker, as
// `- --` does; a code fence; an HTML block; a directive; and a task's box. The words are those
// after the caret on its line, after any mark the caret's place follows, in a quote, a numbered
// list and a nested item, on the marker line or a later line of the item's words, and the line
// after it that goes on with the paragraph the key splits at the line's end, which becomes the
// first line of the new item's content. The caret ends before the backslash, so the words typed
// there go before the words it escapes. Where that later line stands four or more columns past the
// new item's content column, GFM would read it as code, so it goes at that column, spaces or tabs
// alike: CommonMark drops a paragraph line's leading spaces and tabs, so its indent was no word of
// the item before the key, nor is it of the editor's, and the new item's words are the line's own.
// Where the words open with a code span whose fence of three or more backticks would open fenced
// code there, as where the span closes on a later line, both of its delimiters take a fence of one
// backtick, or of two where its code holds a single one, so GFM reads the editor's code span,
// which the caret ends before: a span after the caret, a span the caret's place at the end of the
// line moves before, the split one, which opens again there, in a numbered item, in a quote and
// with words and lines after it. Where its code holds runs of both one and two backticks, the span
// keeps its fence and goes on the new item's first line as GFM reads its code, each line ending in
// it written as one space and each column of a later line past its containers', the quotes and the
// item's content column, kept as the code it is, from a caret before the span and from one on any
// of its lines; a line after the span still moves with a wider number. A line after the marker
// line, four or more columns past the item's content column, that opens with such a span, which
// closes on a later line, goes at the new item's content column with the span written so too, with
// words after it, in a quote and after a hard break the key takes out. A line after
// the marker line that opens with such a span and closes it there goes on with the paragraph and
// opens no fence, and one that opens with three backticks and nothing after them on that line is
// fenced code already, which the new item takes as it is. Where the caret stands before blanks that
// the new item keeps as its marker's padding, words typed there take that padding's width off its
// content column, which a later line of a code span of its words would then keep as code: such a
// span goes on the new item's line as GFM reads its code, its fence kept, each line ending in it
// written as one space and each column of a later line past its containers' kept, so GFM reads the
// editor's code after the key and after the words typed, in a bullet, a numbered item and a quote,
// for a span that opens the words or comes later on the line, and with code columns on a later
// line. The line the key leaves before the caret
// stays words too: where what is left of it would read as block syntax, judged with the lines
// before it, as `-` or `==` under a paragraph's line, which underlines a heading, `#` there, an
// empty heading, `***`, a thematic break, or `#`, `-` or `---` right after the marker, a backslash
// escapes its first character, or a number's `.` or `)`; a line left that reads as words, as `1.`
// or `+` under a paragraph's line, which cannot interrupt it, stays as it is. A backslash hard
// break that ends the line the key leaves stays, with `[]()` after it, for a caret at the end of
// that line, which stands after the break, as for one at the start of the next line, so the line
// stays words. Where a split at the start of a later line of a code
// span would leave its closing delimiter of three or more backticks first on that line less than
// four columns past the item's content column, or on a line that lacks one of the item's quotes,
// which would open fenced code, the code before the caret ends with the space GFM reads the line
// break as, then the columns of that line past its containers' before the caret, right before that
// delimiter on the line before, as the editor's code ends with the line break it holds and those
// columns, in a quote, inside a mark and on a lazy line. Four or more columns past it, the
// delimiter opens no fenced code, and it goes where the caret stands, after those columns. GFM
// reads the editor's items and words after the key (`runs`) and after `Zed` typed at the caret
// (`typed`), and the two items the key leaves, their words joined with the whitespace CommonMark
// drops between them, hold the words GFM read in the item before the key, their code spans its
// code, no more and no less, a code span's line endings read as the spaces they are
// (`expectWordsKept`). `|` marks the caret, before the key and after it.
for (const [before, after, runs, typed] of [
  [
    "- Monday| - Friday",
    "- Monday\n- | \\- Friday",
    plainItems("Monday", "- Friday"),
    plainItems("Monday", "Zed - Friday"),
  ],
  ["- a|- y", "- a\n- |\\- y", plainItems("a", "- y"), plainItems("a", "Zed- y")],
  ["- a|+ y", "- a\n- |\\+ y", plainItems("a", "+ y"), plainItems("a", "Zed+ y")],
  ["- a|* y", "- a\n- |\\* y", plainItems("a", "* y"), plainItems("a", "Zed* y")],
  [
    "- see|1. Intro",
    "- see\n- |1\\. Intro",
    plainItems("see", "1. Intro"),
    plainItems("see", "Zed1. Intro"),
  ],
  [
    "- in 2024| 1. done",
    "- in 2024\n- | 1\\. done",
    plainItems("in 2024", "1. done"),
    plainItems("in 2024", "Zed 1. done"),
  ],
  ["- a|1) y", "- a\n- |1\\) y", plainItems("a", "1) y"), plainItems("a", "Zed1) y")],
  ["- a|3) y", "- a\n- |3\\) y", plainItems("a", "3) y"), plainItems("a", "Zed3) y")],
  [
    "1. Step|- detail",
    "1. Step\n2. |\\- detail",
    plainItems("Step", "- detail"),
    plainItems("Step", "Zed- detail"),
  ],
  [
    "- a|---\n- b",
    "- a\n- |\\---\n- b",
    plainItems("a", "---", "b"),
    plainItems("a", "Zed---", "b"),
  ],
  ["- a|--", "- a\n- |\\--", plainItems("a", "--"), plainItems("a", "Zed--")],
  ["- a|***", "- a\n- |\\***", plainItems("a", "***"), plainItems("a", "Zed***")],
  ["- a|# y", "- a\n- |\\# y", plainItems("a", "# y"), plainItems("a", "Zed# y")],
  ["- a|### y", "- a\n- |\\### y", plainItems("a", "### y"), plainItems("a", "Zed### y")],
  ["- a|> y", "- a\n- |\\> y", plainItems("a", "> y"), plainItems("a", "Zed> y")],
  ["- a|```js", "- a\n- |\\```js", plainItems("a", "```js"), plainItems("a", "Zed```js")],
  ["- a|~~~ y", "- a\n- |\\~~~ y", plainItems("a", "~~~ y"), plainItems("a", "Zed~~~ y")],
  [
    "- a|<div> y",
    "- a\n- |[]()<div> y",
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["<div>", "html"],
          [" y", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["<div>", "html"],
          [" y", ""],
        ],
      ],
    ],
  ],
  [
    "- a|:::note y",
    "- a\n- |\\:::note y",
    plainItems("a", ":::note y"),
    plainItems("a", "Zed:::note y"),
  ],
  ["- a|[ ] y", "- a\n- |\\[ ] y", plainItems("a", "[ ] y"), plainItems("a", "Zed[ ] y")],
  ["- a| [x] y", "- a\n- | \\[x] y", plainItems("a", "[x] y"), plainItems("a", "Zed [x] y")],
  ["- a|\n  2. b", "- a\n- |\n  2\\. b", plainItems("a", "2. b"), plainItems("a", "Zed\n2. b")],
  [
    "1. a|\n   2. b",
    "1. a\n2. |\n   2\\. b",
    plainItems("a", "2. b"),
    plainItems("a", "Zed\n2. b"),
  ],
  ["- a|\n      2. b", "- a\n- |\n  2\\. b", plainItems("a", "2. b"), plainItems("a", "Zed\n2. b")],
  ["- a|\n\t\t2. b", "- a\n- |\n  2\\. b", plainItems("a", "2. b"), plainItems("a", "Zed\n2. b")],
  [
    "1. a|\n       2. b",
    "1. a\n2. |\n   2\\. b",
    plainItems("a", "2. b"),
    plainItems("a", "Zed\n2. b"),
  ],
  [
    "1. a|\n   \t   2. b",
    "1. a\n2. |\n   2\\. b",
    plainItems("a", "2. b"),
    plainItems("a", "Zed\n2. b"),
  ],
  [
    "9. a|\n       2. b",
    "9. a\n10. |\n    2\\. b",
    plainItems("a", "2. b"),
    plainItems("a", "Zed\n2. b"),
  ],
  [
    "> - a|\n>       2. b",
    "> - a\n> - |\n>   2\\. b",
    plainItems("a", "2. b"),
    plainItems("a", "Zed\n2. b"),
  ],
  [
    "- a|\n      more\n      c\n- d",
    "- a\n- |\n  more\n      c\n- d",
    plainItems("a", "more\nc", "d"),
    plainItems("a", "Zed\nmore\nc", "d"),
  ],
  [
    "- a|\n      \u00a02. b",
    "- a\n- |\n  \u00a02. b",
    plainItems("a", "\u00a02. b"),
    plainItems("a", "Zed\n\u00a02. b"),
  ],
  [
    "- [Bold\\|\n](https://x.y) - y",
    "- [Bold\\\n](https://x.y)\n- | \\- y",
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [["- y", ""]]],
    ],
    [
      [null, [["Bold", "link https://x.y"]]],
      [null, [["Zed - y", ""]]],
    ],
  ],
  [
    "- **x|** - y",
    "- **x**\n- | \\- y",
    [
      [null, [["x", "strong"]]],
      [null, [["- y", ""]]],
    ],
    [
      [null, [["x", "strong"]]],
      [null, [["Zed - y", ""]]],
    ],
  ],
  ["> - a|- y", "> - a\n> - |\\- y", plainItems("a", "- y"), plainItems("a", "Zed- y")],
  [
    "- x\n  - a|> y",
    "- x\n  - a\n  - |\\> y",
    plainItems("x", "a", "> y"),
    plainItems("x", "a", "Zed> y"),
  ],
  ["1. a| - y", "1. a\n2. | \\- y", plainItems("a", "- y"), plainItems("a", "Zed - y")],
  [
    "- a|```js\n  x```",
    "- a\n- |`js\n  x`",
    [
      [null, [["a", ""]]],
      [null, [["js\nx", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\nx", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a ```js|\n  x```",
    "- a \n- |`js\n  x`",
    [
      [null, [["a", ""]]],
      [null, [["js\nx", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\nx", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a ```j|s\n  x```",
    "- a ```j```\n- |`s\n  x`",
    [
      [
        null,
        [
          ["a ", ""],
          ["j", "inlineCode"],
        ],
      ],
      [null, [["s\nx", "inlineCode"]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["j", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["s\nx", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a|```js\n  `b` x```",
    "- a\n- |``js\n  `b` x``",
    [
      [null, [["a", ""]]],
      [null, [["js\n`b` x", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\n`b` x", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "1. a|```js\n   x```",
    "1. a\n2. |`js\n   x`",
    [
      [null, [["a", ""]]],
      [null, [["js\nx", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\nx", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "> - a|```js\n>   x```",
    "> - a\n> - |`js\n>   x`",
    [
      [null, [["a", ""]]],
      [null, [["js\nx", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\nx", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a|```js\n  x``` more\n  y",
    "- a\n- |`js\n  x` more\n  y",
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["js\nx", "inlineCode"],
          [" more\ny", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js\nx", "inlineCode"],
          [" more\ny", ""],
        ],
      ],
    ],
  ],
  [
    "- a|```js\n  `b` ``c`` x```",
    "- a\n- |```js `b` ``c`` x```",
    [
      [null, [["a", ""]]],
      [null, [["js `b` ``c`` x", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js `b` ``c`` x", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a ```j|s\n  `b` ``c`` x```",
    "- a ```j```\n- |```s `b` ``c`` x```",
    [
      [
        null,
        [
          ["a ", ""],
          ["j", "inlineCode"],
        ],
      ],
      [null, [["s `b` ``c`` x", "inlineCode"]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["j", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["s `b` ``c`` x", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "9. a|```js\n   `b` ``c`` x```\n   y",
    "9. a\n10. |```js `b` ``c`` x```\n    y",
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["js `b` ``c`` x", "inlineCode"],
          ["\ny", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js `b` ``c`` x", "inlineCode"],
          ["\ny", ""],
        ],
      ],
    ],
  ],
  [
    "> - a|```js\n>   `b` ``c`` x```",
    "> - a\n> - |```js `b` ``c`` x```",
    [
      [null, [["a", ""]]],
      [null, [["js `b` ``c`` x", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["js `b` ``c`` x", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a|\n  ```js x```\n  more",
    "- a\n- |\n  ```js x```\n  more",
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["js x", "inlineCode"],
          ["\nmore", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed\n", ""],
          ["js x", "inlineCode"],
          ["\nmore", ""],
        ],
      ],
    ],
  ],
  [
    "- a|\n  ```js\n  x```",
    "- a\n- |\n  ```js\n  x```",
    [
      [null, [["a", ""]]],
      [null, []],
    ],
    [
      [null, [["a", ""]]],
      [null, [["Zed", ""]]],
    ],
  ],
  [
    "- Alpha| ```js\n  Bravo```\n- Charlie",
    "- Alpha\n- | ```js Bravo```\n- Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["js Bravo", "inlineCode"]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "1. Alpha| ```js\n   Bravo```\n2. Charlie",
    "1. Alpha\n2. | ```js Bravo```\n2. Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["js Bravo", "inlineCode"]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "> - Alpha| ```js\n>   Bravo```\n> - Charlie",
    "> - Alpha\n> - | ```js Bravo```\n> - Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["js Bravo", "inlineCode"]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- Alpha| `js\n  Bravo`\n- Charlie",
    "- Alpha\n- | `js Bravo`\n- Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["js Bravo", "inlineCode"]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- Alpha| x `js\n  Bravo`\n- Charlie",
    "- Alpha\n- | x `js Bravo`\n- Charlie",
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["x ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed x ", ""],
          ["js Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- Alpha| `js\n     Bravo`\n- Charlie",
    "- Alpha\n- | `js    Bravo`\n- Charlie",
    [
      [null, [["Alpha", ""]]],
      [null, [["js    Bravo", "inlineCode"]]],
      [null, [["Charlie", ""]]],
    ],
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed ", ""],
          ["js    Bravo", "inlineCode"],
        ],
      ],
      [null, [["Charlie", ""]]],
    ],
  ],
  [
    "- Alpha\n  |2. more\n- Bravo",
    "- Alpha\n- |2\\. more\n- Bravo",
    plainItems("Alpha", "2. more", "Bravo"),
    plainItems("Alpha", "Zed2. more", "Bravo"),
  ],
  [
    "- Alpha\n  ab |- cd\n- Bravo",
    "- Alpha\n  ab \n- |\\- cd\n- Bravo",
    plainItems("Alpha\nab", "- cd", "Bravo"),
    plainItems("Alpha\nab", "Zed- cd", "Bravo"),
  ],
  [
    "- Alpha\n  more|\n  2. x\n- Bravo",
    "- Alpha\n  more\n- |\n  2\\. x\n- Bravo",
    plainItems("Alpha\nmore", "2. x", "Bravo"),
    plainItems("Alpha\nmore", "Zed\n2. x", "Bravo"),
  ],
  [
    "- x ```a\n  bc|de\n  ` `` f```",
    "- x ```a\n  bc```\n- |```de ` `` f```",
    [
      [
        null,
        [
          ["x ", ""],
          ["a\nbc", "inlineCode"],
        ],
      ],
      [null, [["de ` `` f", "inlineCode"]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a\nbc", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["de ` `` f", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "> - x ```a\n>   bc|de\n>   ` `` f```",
    "> - x ```a\n>   bc```\n> - |```de ` `` f```",
    [
      [
        null,
        [
          ["x ", ""],
          ["a\nbc", "inlineCode"],
        ],
      ],
      [null, [["de ` `` f", "inlineCode"]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a\nbc", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["de ` `` f", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- x ```a\n  |bc\n  d```\n- Bravo",
    "- x ```a ```\n- |`bc\n  d`\n- Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [null, [["bc\nd", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc\nd", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- x ``` a\n  |bc ```\n- Bravo",
    "- x ``` a  ```\n- |``` bc ```\n- Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- Alpha\n  more ```a\n  |bc```\n- Bravo",
    "- Alpha\n  more ```a ```\n- |```bc```\n- Bravo",
    [
      [
        null,
        [
          ["Alpha\nmore ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["Alpha\nmore ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "> - x ```a\n>   |bc\n>   d```",
    "> - x ```a ```\n> - |`bc\n>   d`",
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [null, [["bc\nd", "inlineCode"]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc\nd", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- x |```\n  a`b``c ```",
    "- x \n- |``` a`b``c ```",
    [
      [null, [["x", ""]]],
      [null, [["a`b``c", "inlineCode"]]],
    ],
    [
      [null, [["x", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["a`b``c", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- x |```\r\n  a`b``c ```",
    "- x \n- |``` a`b``c ```",
    [
      [null, [["x", ""]]],
      [null, [["a`b``c", "inlineCode"]]],
    ],
    [
      [null, [["x", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["a`b``c", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- x |```a\n      bc ` `` d```",
    "- x \n- |```a     bc ` `` d```",
    [
      [null, [["x", ""]]],
      [null, [["a     bc ` `` d", "inlineCode"]]],
    ],
    [
      [null, [["x", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["a     bc ` `` d", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- x |``` a\n  `b``c\n      ```",
    "- x \n- |``` a `b``c     ```",
    [
      [null, [["x", ""]]],
      [null, [["a `b``c    ", "inlineCode"]]],
    ],
    [
      [null, [["x", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["a `b``c    ", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- x ```a\n      |bc```\n- Bravo",
    "- x ```a\n      ```\n- |```bc```\n- Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a\n    ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a\n    ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- x ```a\n    |bc```\n- Bravo",
    "- x ```a   ```\n- |```bc```\n- Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a   ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a   ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "> - x ```a\n>       |bc```\n> - Bravo",
    "> - x ```a\n>       ```\n> - |```bc```\n> - Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a\n    ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a\n    ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- **x ```a\n    |bc```**\n- Bravo",
    "- **x ```a   ```**\n- **|```bc```**\n- Bravo",
    [
      [
        null,
        [
          ["x ", "strong"],
          ["a   ", "inlineCode+strong"],
        ],
      ],
      [null, [["bc", "inlineCode+strong"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", "strong"],
          ["a   ", "inlineCode+strong"],
        ],
      ],
      [
        null,
        [
          ["Zed", "strong"],
          ["bc", "inlineCode+strong"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- x ```a\n |bc```\n- Bravo",
    "- x ```a  ```\n- |```bc```\n- Bravo",
    [
      [
        null,
        [
          ["x ", ""],
          ["a  ", "inlineCode"],
        ],
      ],
      [null, [["bc", "inlineCode"]]],
      [null, [["Bravo", ""]]],
    ],
    [
      [
        null,
        [
          ["x ", ""],
          ["a  ", "inlineCode"],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["bc", "inlineCode"],
        ],
      ],
      [null, [["Bravo", ""]]],
    ],
  ],
  [
    "- Alpha\n  -|x\n- Bravo",
    "- Alpha\n  \\-\n- |x\n- Bravo",
    plainItems("Alpha\n-", "x", "Bravo"),
    plainItems("Alpha\n-", "Zedx", "Bravo"),
  ],
  [
    "- Alpha\n  ==|x\n- Bravo",
    "- Alpha\n  \\==\n- |x\n- Bravo",
    plainItems("Alpha\n==", "x", "Bravo"),
    plainItems("Alpha\n==", "Zedx", "Bravo"),
  ],
  [
    "- Alpha\n  #|x\n- Bravo",
    "- Alpha\n  \\#\n- |x\n- Bravo",
    plainItems("Alpha\n#", "x", "Bravo"),
    plainItems("Alpha\n#", "Zedx", "Bravo"),
  ],
  [
    "- Alpha\n  ***|x\n- Bravo",
    "- Alpha\n  \\***\n- |x\n- Bravo",
    plainItems("Alpha\n***", "x", "Bravo"),
    plainItems("Alpha\n***", "Zedx", "Bravo"),
  ],
  [
    "- Alpha\n  -\\\n  |x\n- Bravo",
    "- Alpha\n  -\\\n  []()\n- |x\n- Bravo",
    plainItems("Alpha\n-", "x", "Bravo"),
    plainItems("Alpha\n-", "Zedx", "Bravo"),
  ],
  [
    "> - Alpha\n>   ==|x",
    "> - Alpha\n>   \\==\n> - |x",
    plainItems("Alpha\n==", "x"),
    plainItems("Alpha\n==", "Zedx"),
  ],
  [
    "- Alpha\n  - Bravo\n    ---|x\n- Charlie",
    "- Alpha\n  - Bravo\n    \\---\n  - |x\n- Charlie",
    plainItems("Alpha", "Bravo\n---", "x", "Charlie"),
    plainItems("Alpha", "Bravo\n---", "Zedx", "Charlie"),
  ],
  ["- #|x", "- \\#\n- |x", plainItems("#", "x"), plainItems("#", "Zedx")],
  ["- ---|x", "- \\---\n- |x", plainItems("---", "x"), plainItems("---", "Zedx")],
  ["- -|x", "- \\-\n- |x", plainItems("-", "x"), plainItems("-", "Zedx")],
  ["- 1.|x", "- 1\\.\n- |x", plainItems("1.", "x"), plainItems("1.", "Zedx")],
  ["1. #|x", "1. \\#\n2. |x", plainItems("#", "x"), plainItems("#", "Zedx")],
  [
    "- Alpha\\|\n  more\n- Bravo",
    "- Alpha\\\n  []()\n- |more\n- Bravo",
    plainItems("Alpha", "more", "Bravo"),
    plainItems("Alpha", "Zedmore", "Bravo"),
  ],
  [
    "- Alpha\n  -\\|\n  Bravo\n- Charlie",
    "- Alpha\n  -\\\n  []()\n- |Bravo\n- Charlie",
    plainItems("Alpha\n-", "Bravo", "Charlie"),
    plainItems("Alpha\n-", "ZedBravo", "Charlie"),
  ],
  [
    "- #\\|\n  Bravo",
    "- #\\\n  []()\n- |Bravo",
    plainItems("#", "Bravo"),
    plainItems("#", "ZedBravo"),
  ],
  [
    "- a|\n      ```x\n      y```",
    "- a\n- |\n  `x\n      y`",
    [
      [null, [["a", ""]]],
      [null, [["x\n    y", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed\n", ""],
          ["x\n    y", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a|\n      ```x\n      y``` z",
    "- a\n- |\n  `x\n      y` z",
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["x\n    y", "inlineCode"],
          [" z", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed\n", ""],
          ["x\n    y", "inlineCode"],
          [" z", ""],
        ],
      ],
    ],
  ],
  [
    "> - a|\n>       ```x\n>       y```",
    "> - a\n> - |\n>   `x\n>       y`",
    [
      [null, [["a", ""]]],
      [null, [["x\n    y", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed\n", ""],
          ["x\n    y", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- a\\|\n      ```x\n      y```",
    "- a\\\n  []()\n- |`x\n      y`",
    [
      [null, [["a", ""]]],
      [null, [["x\n    y", "inlineCode"]]],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["x\n    y", "inlineCode"],
        ],
      ],
    ],
  ],
] as const) {
  test(`the newline key leaves no block syntax in the words it splits: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    const source = before.replace("|", "");
    expect(pressNewline(source, before.indexOf("|"))).toEqual({ caret, text });
    expect(itemRuns(text)).toEqual(runs);
    expect(itemRuns(typeZed(text, caret))).toEqual(typed);
    expectWordsKept(source, text);
  });
}

// A list item line is a line of the item's own paragraph only. A line that GFM reads as part of a
// heading, a quote or code inside an item is none, also where that block starts on the item's
// marker line: there the newline key is the browser's own, as outside a list, so the editor's
// stored Markdown keeps the block. That holds on every line of the block, before, inside and after
// its words, on the marker line with the caret before the marker too, for a heading written with
// `#` or underlined with `===` or `---`, a quote, fenced code and indented code, in a bullet, a
// numbered and a task list, at the first level and in a sublist, on the marker line and on a later
// line of the item, and in a quote that holds the list. `|` marks the caret.
for (const marked of [
  "- # Title |more",
  "- # Title| more",
  "- ## Plan |today",
  "1. # Heading |words",
  "- Alpha\n  - # Title |more",
  "- # |Title",
  "- # Title|",
  "- # Title| #",
  "- # a\\|",
  "|- # Title\n- Bravo",
  "- # Head|ing\n- Bravo",
  "1. ## Head|ing\n2. Bravo",
  "- Ti|tle\n  ===\n- Bravo",
  "- Ti|tle\n  ---\n- Bravo",
  "- Alpha\n  # Head|ing\n- Bravo",
  "- > a |b",
  "1. > a |b",
  "- Alpha\n  - > a |b",
  "- > a b|",
  "- > |a b",
  "- > a b|\n  > c",
  "- > a b\n  > c|",
  "- > a |- b",
  "- > quoted| words\n- Bravo",
  "- Alpha\n  > quoted| words\n- Bravo",
  "- >|\n  > b",
  "- |>\n  > b",
  "- >|\n  > - b",
  "- >|",
  "- Alpha\n  - >|\n    > - b\n- Bravo",
  "- ```js|\n  code\n  ```\n- Bravo",
  "- ```js\n  co|de\n  ```\n- Bravo",
  "- ```js\n  code\n  ```|\n- Bravo",
  "- ~~~|\n  code\n  ~~~",
  "1. ```|\n   code\n   ```",
  "- Alpha\n  - ```js|\n    code\n    ```\n- Bravo",
  "- Alpha\n  ```\n  co|de\n  ```\n- Bravo",
  "- Alpha\n\n      co|de\n- Bravo",
  "- [ ] Alpha\n  # Head|ing\n- [ ] Bravo",
  "- [x] Alpha\n  > quo|ted\n- [ ] Bravo",
  "- [ ] Alpha\n  ```\n  co|de\n  ```\n- [ ] Bravo",
  "> - # Title |more",
  "> - > a |b",
  "> - >|\n>   > > - b",
  "> - Alpha\n>   # Ti|tle",
  "> - ```|\n>   code\n>   ```",
]) {
  test(`the newline key in a heading, a quote or code inside an item is the browser's: ${JSON.stringify(marked)}`, () => {
    expect(listNewlineEdit(marked.replace("|", ""), marked.indexOf("|"))).toBeUndefined();
  });
}

// A reference definition that opens an item on its marker line is no paragraph of the item, so its
// line is no list item line for the newline key, which is the browser's own there, at the first
// level and in a sublist, though Tab and Shift+Tab move that item. `|` marks the caret.
for (const marked of [
  "|- [r]: /u\n  - b",
  "- |[r]: /u\n  - b",
  "- [r]|: /u\n  - b",
  "- [r]: /u|\n  - b",
  "- [r]: /u|\n\n  - b",
  "- a\n  - [r]: /u|\n    - b",
]) {
  test(`the newline key on a reference definition that opens an item is the browser's: ${JSON.stringify(marked)}`, () => {
    expect(listNewlineEdit(marked.replace("|", ""), marked.indexOf("|"))).toBeUndefined();
  });
}

// The line the key leaves can read as a table's delimiter row under a line that holds a `|`, which
// GFM would read with it as a table, where both were words of one paragraph: `-|-`, `:-|-:` and
// `|-|-|`, at the caret. Where a hard break ends the line, the item keeps the break, with `[]()`
// after it, for a caret at the line's end and at the start of the next line, and the line holds
// its backslash, so it reads as no row. So can the paragraph's next line under the new
// item's first line, the words after the caret, where it read as none under the whole line, which
// held more cells: `-|-` under `x | y`, the end of `a | x | y`, before the next item, in a
// numbered item and in a quote, `:-|-:` there too, and `-|-` under `b | c` with no item after it.
// So can a later line at the end of the item's first line, where the paragraph's lazy lines move
// to the new item's content column and GFM reads a table in them, where lazy lines hold none:
// `-|-` under `x | y`, the new item's first line or a later one. A backslash escapes its first
// character, as the editor's writer escapes a line that would read so, and GFM reads both lines as
// the item's words, in no table (`blocks`), as the editor's items hold them. `^` marks the caret,
// before the key and after it, since `|` is a table's.
for (const [before, after, blocks] of [
  ["- a | b\n  -|-^x", "- a | b\n  \\-|-\n- ^x", [["a | b\n-|-"], ["x"]]],
  ["- a | b\n  :-|-:^x", "- a | b\n  \\:-|-:\n- ^x", [["a | b\n:-|-:"], ["x"]]],
  ["- a | b\n  |-|-|^x", "- a | b\n  \\|-|-|\n- ^x", [["a | b\n|-|-|"], ["x"]]],
  ["- a | b\n  -|-\\^\n  x", "- a | b\n  -|-\\\n  []()\n- ^x", [["a | b\n-|-"], ["x"]]],
  ["- a | b\n  -|-\\\n  ^x", "- a | b\n  -|-\\\n  []()\n- ^x", [["a | b\n-|-"], ["x"]]],
  [
    "- a | ^x | y\n  -|-\n- Bravo",
    "- a | \n- ^x | y\n  \\-|-\n- Bravo",
    [["a |"], ["x | y\n-|-"], ["Bravo"]],
  ],
  ["- a | ^b | c\n  -|-", "- a | \n- ^b | c\n  \\-|-", [["a |"], ["b | c\n-|-"]]],
  ["1. a | ^x | y\n   -|-", "1. a | \n2. ^x | y\n   \\-|-", [["a |"], ["x | y\n-|-"]]],
  ["> - a | ^x | y\n>   -|-", "> - a | \n> - ^x | y\n>   \\-|-", [["a |"], ["x | y\n-|-"]]],
  ["- a | ^x | y\n  :-|-:", "- a | \n- ^x | y\n  \\:-|-:", [["a |"], ["x | y\n:-|-:"]]],
  [
    "- a | b | c^\nx | y\n-|-",
    "- a | b | c\n- ^\n  x | y\n  \\-|-",
    [["a | b | c"], ["x | y\n-|-"]],
  ],
  [
    "- a | b | c^\nw\nx | y\n-|-",
    "- a | b | c\n- ^\n  w\n  x | y\n  \\-|-",
    [["a | b | c"], ["w\nx | y\n-|-"]],
  ],
] as const) {
  test(`the newline key leaves no table delimiter row: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("^");
    const text = after.replace("^", "");
    const source = before.replace("^", "");
    expect(pressNewline(source, before.indexOf("^"))).toEqual({ caret, text });
    expect(itemBlocks(text)).toEqual(blocks);
    expectWordsKept(source, text);
  });
}

// So can a table's header row under the paragraph, which reads as a delimiter row too, as `-|-`:
// before the key the paragraph's last line, `a | x | y`, held more cells, and GFM read `-|-` as
// the header of the table under the paragraph, but under the new item's first line, `x | y`, it
// would make the two a table whose header is the new item's words. A backslash escapes its first
// character, as above, and GFM reads `x | y` as the new item's words and the table under them
// with its header row, as the editor holds them, before and after `Zed` typed at the caret
// (`blocks`, `typed`). `^` marks the caret, before the key and after it, since `|` is a table's.
for (const [before, after, blocks, typed] of [
  [
    "- a | ^x | y\n  -|-\n  -|-",
    "- a | \n- ^x | y\n  \\-|-\n  -|-",
    [["a |"], ["x | y", "table"]],
    [["a |"], ["Zedx | y", "table"]],
  ],
  [
    "- a | ^x | y\n  --|--\n  --|--\n  1 | 2",
    "- a | \n- ^x | y\n  \\--|--\n  --|--\n  1 | 2",
    [["a |"], ["x | y", "table"]],
    [["a |"], ["Zedx | y", "table"]],
  ],
  [
    "- Alpha^ | Xeno | Yak\n  | -- | -- |\n  | --- | --- |\n  | 1 | 2 |\n",
    "- Alpha\n- ^ | Xeno | Yak\n   | \\-- | -- |\n   | --- | --- |\n   | 1 | 2 |\n",
    [["Alpha"], ["| Xeno | Yak", "table"]],
    [["Alpha"], ["Zed | Xeno | Yak", "table"]],
  ],
] as const) {
  test(`the newline key keeps a table's header row under the new item's words: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("^");
    const text = after.replace("^", "");
    expect(pressNewline(before.replace("^", ""), before.indexOf("^"))).toEqual({ caret, text });
    expect(itemBlocks(text)).toEqual(blocks);
    expect(itemBlocks(typeZed(text, caret))).toEqual(typed);
  });
}

// A row of a GFM table, its header row, its delimiter row or a body row, is no line of an item's
// words: there the newline is the browser's own, as in a table outside a list. So it is on an
// item's marker line where the table starts there, at the first level and in a nested item, after a
// paragraph of the item, in a numbered item, in a table written with no outer `|` and in a quote.
// `^` marks the caret, since `|` is a table's.
for (const marked of [
  "- Alpha\n\n  | a | b |\n  | - | - |\n  | 1^ | 2 |\n- Bravo",
  "- | a^ | b |\n  | - | - |\n  | 1 | 2 |\n- Bravo",
  "- Alpha\n  - | a^ | b |\n    | - | - |\n- Bravo",
  "1. Alpha\n\n   | a^ | b |\n   | - | - |\n2. Bravo",
  "- alpha | be^ta\n  --- | ---\n  gamma | delta",
  "- alpha | beta\n  --^- | ---\n  gamma | delta",
  "- alpha | beta\n  --- | ---\n  ga^mma | delta",
  "> - a | b\n>   -|-\n>   c^ | d",
]) {
  test(`the newline key in a table's row is the browser's: ${JSON.stringify(marked)}`, () => {
    expect(listNewlineEdit(marked.replace("^", ""), marked.indexOf("^"))).toBeUndefined();
  });
}

// A backslash at the end of a paragraph's last line is no hard break but a word: GFM reads it so
// before the key, and the editor keeps it at the end of the item's words, where GFM reads it so
// after the key too. Only right before the end of a line the paragraph goes on past is it a hard
// break, which goes (above). So the newline key at the end of such a line leaves the backslash
// where it is: on the marker line and on a later line, after a mark, before the next item, and
// before a blank line and the item's next paragraph. The new item takes that paragraph as its
// words: the editor's new item holds an empty paragraph before it, which Markdown cannot write, so
// words typed there join it, as after any split at that place. GFM reads the editor's items
// (`items`) and words (`runs`) after the key, and its words after `Zed` typed at the caret
// (`typed`). `|` marks the caret, before the key and after it.
for (const [before, after, items, runs, typed] of [
  [
    "- a\\|",
    "- a\\\n- |",
    [
      ["a\\", null, 1, null],
      ["", null, 1, null],
    ],
    [
      [null, [["a\\", ""]]],
      [null, []],
    ],
    plainItems("a\\", "Zed"),
  ],
  [
    "- a\\|\n- b",
    "- a\\\n- |\n- b",
    [
      ["a\\", null, 1, null],
      ["", null, 1, null],
      ["b", null, 1, null],
    ],
    [
      [null, [["a\\", ""]]],
      [null, []],
      [null, [["b", ""]]],
    ],
    plainItems("a\\", "Zed", "b"),
  ],
  [
    "- a\\|\n\n  more",
    "- a\\\n\n- |\n  more",
    [
      ["a\\", null, 1, null],
      ["more", null, 1, null],
    ],
    plainItems("a\\", "more"),
    plainItems("a\\", "Zed\nmore"),
  ],
  [
    "- *a*\\|",
    "- *a*\\\n- |",
    [
      ["\\", null, 1, null],
      ["", null, 1, null],
    ],
    [
      [
        null,
        [
          ["a", "emphasis"],
          ["\\", ""],
        ],
      ],
      [null, []],
    ],
    [
      [
        null,
        [
          ["a", "emphasis"],
          ["\\", ""],
        ],
      ],
      [null, [["Zed", ""]]],
    ],
  ],
  [
    "- Alpha\n  b\\|\n- Bravo",
    "- Alpha\n  b\\\n- |\n- Bravo",
    [
      ["Alpha\nb\\", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      [null, [["Alpha\nb\\", ""]]],
      [null, []],
      [null, [["Bravo", ""]]],
    ],
    plainItems("Alpha\nb\\", "Zed", "Bravo"),
  ],
] as const) {
  test(`the newline key keeps a backslash that ends a paragraph: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(items);
    expect(itemRuns(text)).toEqual(runs);
    expect(itemRuns(typeZed(text, caret))).toEqual(typed);
  });
}

// At the start of an item's words, or before them on its line, where the editor has no place and
// reads the caret at the start of the words (the line's start, the indent, a quote prefix, the
// marker, its padding or a task's box), the newline key splits the item at that start: a new empty
// item goes above it, its indent as spaces, its marker and one space, and for a task an unchecked
// box and one space, as the editor's Enter writes one, and the split item keeps its own line with
// all its words, a task's box among them, as it was, tabs included, but for a number that counts
// on. An item with nothing after its marker cannot interrupt a paragraph, so where the new empty
// item opens its list right after one, a blank line goes before it. The caret ends at the start
// of the words, where GFM and the editor start them: after a task's box that two or more blanks
// follow, right after the one blank that ends the box, so the other blanks stay in the words,
// after what is typed there.
for (const [before, at, after, caret, items, typed] of [
  [
    "- [x] Bravo",
    0,
    "- [ ] \n- [x] Bravo",
    13,
    [
      ["[ ]", null, 1, null],
      ["Bravo", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["ZedBravo", null, 1, true],
    ],
  ],
  [
    "- [x] Bravo",
    3,
    "- [ ] \n- [x] Bravo",
    13,
    [
      ["[ ]", null, 1, null],
      ["Bravo", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["ZedBravo", null, 1, true],
    ],
  ],
  [
    "- [x] a",
    6,
    "- [ ] \n- [x] a",
    13,
    [
      ["[ ]", null, 1, null],
      ["a", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zeda", null, 1, true],
    ],
  ],
  [
    "- [x]\ta",
    6,
    "- [ ] \n- [x]\ta",
    13,
    [
      ["[ ]", null, 1, null],
      ["a", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zeda", null, 1, true],
    ],
  ],
  [
    "- [x]\ta",
    5,
    "- [ ] \n- [x]\ta",
    13,
    [
      ["[ ]", null, 1, null],
      ["a", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zeda", null, 1, true],
    ],
  ],
  [
    "- [ ]\ta",
    6,
    "- [ ] \n- [ ]\ta",
    13,
    [
      ["[ ]", null, 1, null],
      ["a", null, 1, false],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zeda", null, 1, false],
    ],
  ],
  [
    "- [ ]   a b",
    8,
    "- [ ] \n- [ ]   a b",
    13,
    [
      ["[ ]", null, 1, null],
      ["  a b", null, 1, false],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zed  a b", null, 1, false],
    ],
  ],
  [
    "- [ ]  b",
    0,
    "- [ ] \n- [ ]  b",
    13,
    [
      ["[ ]", null, 1, null],
      [" b", null, 1, false],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zed b", null, 1, false],
    ],
  ],
  [
    "-   [ ] Alpha\n-   [x] Bravo",
    0,
    "- [ ] \n-   [ ] Alpha\n-   [x] Bravo",
    15,
    [
      ["[ ]", null, 1, null],
      ["Alpha", null, 1, false],
      ["Bravo", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["ZedAlpha", null, 1, false],
      ["Bravo", null, 1, true],
    ],
  ],
  [
    "1.  [x] a",
    0,
    "1. [ ] \n2.  [x] a",
    16,
    [
      ["[ ]", null, 1, null],
      ["a", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zeda", null, 1, true],
    ],
  ],
  [
    "-   Alpha",
    0,
    "- \n-   Alpha",
    7,
    [
      ["", null, 1, null],
      ["Alpha", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedAlpha", null, 1, null],
    ],
  ],
  [
    "-   Alpha",
    2,
    "- \n-   Alpha",
    7,
    [
      ["", null, 1, null],
      ["Alpha", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedAlpha", null, 1, null],
    ],
  ],
  [
    "-\tAlpha",
    0,
    "- \n-\tAlpha",
    5,
    [
      ["", null, 1, null],
      ["Alpha", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedAlpha", null, 1, null],
    ],
  ],
  [
    "1.  Alpha",
    0,
    "1. \n2.  Alpha",
    8,
    [
      ["", null, 1, null],
      ["Alpha", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedAlpha", null, 1, null],
    ],
  ],
  [
    "> -   Alpha",
    2,
    "> - \n> -   Alpha",
    11,
    [
      ["", null, 1, null],
      ["Alpha", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedAlpha", null, 1, null],
    ],
  ],
  [
    "1. [x]\ta",
    7,
    "1. [ ] \n2. [x]\ta",
    15,
    [
      ["[ ]", null, 1, null],
      ["a", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zeda", null, 1, true],
    ],
  ],
  [
    "> - [x]\ta",
    8,
    "> - [ ] \n> - [x]\ta",
    17,
    [
      ["[ ]", null, 1, null],
      ["a", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zeda", null, 1, true],
    ],
  ],
  [
    "- [x]\ta\n- [ ] b",
    6,
    "- [ ] \n- [x]\ta\n- [ ] b",
    13,
    [
      ["[ ]", null, 1, null],
      ["a", null, 1, true],
      ["b", null, 1, false],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zeda", null, 1, true],
      ["b", null, 1, false],
    ],
  ],
  [
    "- Bravo",
    0,
    "- \n- Bravo",
    5,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedBravo", null, 1, null],
    ],
  ],
  [
    "1. Bravo",
    1,
    "1. \n2. Bravo",
    7,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedBravo", null, 1, null],
    ],
  ],
  [
    "> - Bravo",
    0,
    "> - \n> - Bravo",
    9,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedBravo", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  - Bravo",
    8,
    "- Alpha\n\n  - \n  - Bravo",
    18,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["Bravo", "Alpha", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["ZedBravo", "Alpha", 2, null],
    ],
  ],
  [
    "Para\n- Bravo",
    5,
    "Para\n\n- \n- Bravo",
    11,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedBravo", null, 1, null],
    ],
  ],
  [
    "- - Bravo",
    4,
    "- - \n  - Bravo",
    9,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["ZedBravo", "", 2, null],
    ],
  ],
  [
    "- - Bravo",
    3,
    "- - \n  - Bravo",
    9,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["ZedBravo", "", 2, null],
    ],
  ],
  // A quote that opens on the line, at the top level or in another item, leaves the paragraph
  // before the line open across it, so the blank line goes before the line there too, inside only
  // the quotes that the line goes on with. A quote that opened on an earlier line needs none.
  [
    "para\n- > - b",
    11,
    "para\n\n- > - \n  > - b",
    19,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedb", "", 2, null],
    ],
  ],
  [
    "para\n- > > - b",
    13,
    "para\n\n- > > - \n  > > - b",
    23,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedb", "", 2, null],
    ],
  ],
  [
    "para\n> - b",
    9,
    "para\n\n> - \n> - b",
    15,
    [
      ["", null, 1, null],
      ["b", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Zedb", null, 1, null],
    ],
  ],
  [
    "- x\n\n  para\n  - > - b",
    20,
    "- x\n\n  para\n\n  - > - \n    > - b",
    30,
    [
      ["x", null, 1, null],
      ["", "x", 2, null],
      ["", "", 3, null],
      ["b", "", 3, null],
    ],
    [
      ["x", null, 1, null],
      ["", "x", 2, null],
      ["", "", 3, null],
      ["Zedb", "", 3, null],
    ],
  ],
  [
    "> para\n> - > - b",
    15,
    "> para\n>\n> - > - \n>   > - b",
    26,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedb", "", 2, null],
    ],
  ],
  [
    "> para\nlazy\n> - > - b",
    20,
    "> para\nlazy\n>\n> - > - \n>   > - b",
    31,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedb", "", 2, null],
    ],
  ],
  [
    "para\n- >\n  > - b",
    15,
    "para\n- >\n  > - \n  > - b",
    22,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedb", "", 2, null],
    ],
  ],
  // Dispatch's readers hold a link reference definition open as they hold a paragraph, so the
  // blank line goes before an emptied line right after one too: at the top level, on an item's
  // line whose quote opens a list, before a quote the line opens, and in a quote and in an item
  // that hold the definition. Where a blank line already stands after the definition, none goes in.
  [
    "[r]: /u\n- b",
    10,
    "[r]: /u\n\n- \n- b",
    14,
    [
      ["", null, 1, null],
      ["b", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Zedb", null, 1, null],
    ],
  ],
  [
    "[r]: /u\n- > - b",
    14,
    "[r]: /u\n\n- > - \n  > - b",
    22,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedb", "", 2, null],
    ],
  ],
  [
    "[r]: /u\n> - b",
    12,
    "[r]: /u\n\n> - \n> - b",
    18,
    [
      ["", null, 1, null],
      ["b", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Zedb", null, 1, null],
    ],
  ],
  [
    "> [r]: /u\n> - b",
    14,
    "> [r]: /u\n>\n> - \n> - b",
    21,
    [
      ["", null, 1, null],
      ["b", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Zedb", null, 1, null],
    ],
  ],
  [
    "- [r]: /u\n  - b",
    14,
    "- [r]: /u\n\n  - \n  - b",
    20,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedb", "", 2, null],
    ],
  ],
  [
    "[r]: /u\n\n- b",
    11,
    "[r]: /u\n\n- \n- b",
    14,
    [
      ["", null, 1, null],
      ["b", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Zedb", null, 1, null],
    ],
  ],
  // A quote with no blank after its `>`, as in `>-`, takes the first space after it on the new
  // marker line as its blank, so that line writes one more there, and the new item stays in each
  // item the line stands in: before a bullet, a number and a tab, and inside an item. A quote that
  // takes its blank, as in `> -`, gets none more.
  [
    ">- > - b",
    7,
    ">- > - \n>   > - b",
    16,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedb", "", 2, null],
    ],
  ],
  [
    ">1. > 1. b",
    9,
    ">1. > 1. \n>    > 2. b",
    20,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedb", "", 2, null],
    ],
  ],
  [
    ">-\t> - b",
    7,
    ">-\t> - \n>    > - b",
    17,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedb", "", 2, null],
    ],
  ],
  [
    "- >- > - b",
    9,
    "- >- > - \n  >   > - b",
    20,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["b", "", 3, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["Zedb", "", 3, null],
    ],
  ],
  [
    "> - > - b",
    8,
    "> - > - \n>   > - b",
    17,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedb", "", 2, null],
    ],
  ],
] as const) {
  test(`the newline key splits an item at the start of its words: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// A lift moves the existing task line instead of writing a new empty one.
test("the newline key lifts an existing empty task with its tab separator", () => {
  const before = "- a\n  - [x] b\n  - [x]\t";
  const after = "- a\n  - [x] b\n- [ ]\t";
  expect(pressNewline(before)).toEqual({ caret: 20, text: after });
  expect(gfmItems(after)).toEqual([
    ["a", null, 1, null],
    ["b", "a", 2, true],
    ["[ ]", null, 1, null],
  ]);
  expect(gfmItems(typeZed(after, 20))).toEqual([
    ["a", null, 1, null],
    ["b", "a", 2, true],
    ["Zed", null, 1, false],
  ]);
});

// A later line of an item's words, indented under the item or lazy at column 0, is a line of the
// item, as the editor holds its paragraph with each line break as a space, and the newline key
// there splits the item as on its marker line: the item keeps the words before the caret, and the
// new item, the next of its list, takes the rest of the line, the paragraph's later lines and the
// item's later blocks, with a numbered item's next number, a task's empty box and the blanks after
// the caret before its words, in a quote, in a sublist, inside markers that share a line, in a
// later paragraph and on a line that only looks like a marker alike. At the end of a line the new
// item's marker line holds no words, and the paragraph's later lines open its content. The
// editor's caret at the start of a line's words, a caret in its quotes and indent included,
// stands after the line break it holds as a space: the split takes the place of that line break,
// with the blanks before it, so the item's words end on the line before and no line of blanks
// parts its paragraph; a hard break there stays, with `[]()` after it, so it stays a break of the
// item's words. GFM reads the editor's items, with its line breaks written as spaces, after the
// key (`items`) and after `Zed` typed at the caret (`typed`). `|` marks the caret, before the key
// and after it.
for (const [before, after, items, typed] of [
  [
    "- One\n  more|",
    "- One\n  more\n- |",
    [
      ["One\nmore", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["One\nmore", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n  more|\n- Bravo",
    "- Zero\n- Alpha\n  more\n- |\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n  mo|re\n- Bravo",
    "- Zero\n- Alpha\n  mo\n- |re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\nmore|\n- Bravo",
    "- Zero\n- Alpha\nmore\n- |\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\nmo|re\n- Bravo",
    "- Zero\n- Alpha\nmo\n- |re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "1. Zero\n2. Alpha\n   more|\n3. Bravo",
    "1. Zero\n2. Alpha\n   more\n3. |\n3. Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "9. Alpha\n   mo|re\n10. Bravo",
    "9. Alpha\n   mo\n10. |re\n10. Bravo",
    [
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha\nmo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "9. Alpha\n   more|\n   even\n10. Bravo",
    "9. Alpha\n   more\n10. |\n    even\n10. Bravo",
    [
      ["Alpha\nmore", null, 1, null],
      ["even", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha\nmore", null, 1, null],
      ["Zed\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- [ ] Zero\n- [x] Alpha\n  mo|re\n- [ ] Bravo",
    "- [ ] Zero\n- [x] Alpha\n  mo\n- [ ] |re\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Alpha\nmo", null, 1, true],
      ["re", null, 1, false],
      ["Bravo", null, 1, false],
    ],
    [
      ["Zero", null, 1, false],
      ["Alpha\nmo", null, 1, true],
      ["Zedre", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "- [ ] Alpha\n  |more\n- [ ] Bravo",
    "- [ ] Alpha\n- [ ] |more\n- [ ] Bravo",
    [
      ["Alpha", null, 1, false],
      ["more", null, 1, false],
      ["Bravo", null, 1, false],
    ],
    [
      ["Alpha", null, 1, false],
      ["Zedmore", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "- Zero\n- Alpha\n  more|\n  - Kid\n- Bravo",
    "- Zero\n- Alpha\n  more\n- |\n  - Kid\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed", null, 1, null],
      ["Kid", "Zed", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n  more|\n  even\n- Bravo",
    "- Zero\n- Alpha\n  more\n- |\n  even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["even", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\nmore|\neven\n- Bravo",
    "- Zero\n- Alpha\nmore\n- |\n  even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["even", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n  |more\n- Bravo",
    "- Zero\n- Alpha\n- |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n | more\n- Bravo",
    "- Zero\n- Alpha\n- |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n|more\n- Bravo",
    "- Zero\n- Alpha\n- |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\\\n  |more\n- Bravo",
    "- Zero\n- Alpha\\\n  []()\n- |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha  \n  |more\n- Bravo",
    "- Zero\n- Alpha  \n  []()\n- |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n  mo|  re\n- Bravo",
    "- Zero\n- Alpha\n  mo\n- |  re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["Zed  re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "> - Alpha\n>   mo|re\n> - Bravo",
    "> - Alpha\n>   mo\n> - |re\n> - Bravo",
    [
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha\nmo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "> - Alpha\n>   |more\n> - Bravo",
    "> - Alpha\n> - |more\n> - Bravo",
    [
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "> - Alpha\nmo|re\n> - Bravo",
    "> - Alpha\nmo\n> - |re\n> - Bravo",
    [
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha\nmo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n  - Alpha\n    mo|re\n- Bravo",
    "- Zero\n  - Alpha\n    mo\n  - |re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", "Zero", 2, null],
      ["re", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", "Zero", 2, null],
      ["Zedre", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n  - Alpha\n    more|\n- Bravo",
    "- Zero\n  - Alpha\n    more\n  - |\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Zed", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- - Bravo\n    mo|re\n- Charlie",
    "- - Bravo\n    mo\n  - |re\n- Charlie",
    [
      ["", null, 1, null],
      ["Bravo\nmo", "", 2, null],
      ["re", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Bravo\nmo", "", 2, null],
      ["Zedre", "", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n\n  Para\n  mo|re\n- Bravo",
    "- Alpha\n\n  Para\n  mo\n- |re\n- Bravo",
    [
      ["Alpha", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  2. Bravo|\n- Charlie",
    "- Alpha\n  2. Bravo\n- |\n- Charlie",
    [
      ["Alpha\n2. Bravo", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha\n2. Bravo", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key on a later line of an item's words splits that item: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(items);
    expect(gfmItems(typeZed(text, caret))).toEqual(typed);
  });
}

// An item whose marker line holds nothing after the marker, or a task's box alone, can hold its
// first paragraph on the lines after it, and the editor holds those words as the item's own: the
// newline key on any line of them, the first included, splits the item there as the editor's
// Enter does, in a bullet, a bare marker's and a numbered item, a task, a quote, and with a
// sublist, a line of words that would open a block and later items. The marker line stays as it
// is, and the new item's marker takes one space after it, whatever blanks the marker line holds,
// where they would widen the new item's padding. At the start of a task's words, the task keeps its
// box and its lines, and a new unchecked empty task goes above it. Where the split
// leaves the task with no words
// before the caret, or gives the new task none, the box writes the empty task as `- [ ]`, keeping
// the box so that words typed after it make the task, though GFM reads `[ ]` alone as words with
// no box; the editor's stored Markdown writes it as `*`, with no box.
// GFM reads the editor's items, with its line breaks written as spaces, after the key (`items`)
// and after `Zed` typed at the caret (`typed`). `|` marks the caret, before the key and after it.
for (const [before, after, items, typed] of [
  [
    "- Zero\n- \n  more\n  ev|en\n- Bravo",
    "- Zero\n- \n  more\n  ev\n- |en\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more\nev", null, 1, null],
      ["en", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more\nev", null, 1, null],
      ["Zeden", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  more\n  even|\n- Bravo",
    "- Zero\n- \n  more\n  even\n- |\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more\neven", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  more\n  |even\n- Bravo",
    "- Zero\n- \n  more\n- |even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["even", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["Zedeven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  mo|re\n  even\n- Bravo",
    "- Zero\n- \n  mo\n- |re\n  even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["re\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["Zedre\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  more|\n  even\n- Bravo",
    "- Zero\n- \n  more\n- |\n  even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["even", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["Zed\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  |more\n  even\n- Bravo",
    "- Zero\n- \n- |more\n  even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["", null, 1, null],
      ["more\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["", null, 1, null],
      ["Zedmore\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  more|\n- Bravo",
    "- Zero\n- \n  more\n- |\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n-\n  mo|re\n- Bravo",
    "- Zero\n-\n  mo\n- |re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n-   \n  mo|re\n- Bravo",
    "- Zero\n-   \n  mo\n- |re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "1. Zero\n2. \n   mo|re\n   even\n3. Bravo",
    "1. Zero\n2. \n   mo\n3. |re\n   even\n3. Bravo",
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["re\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["Zedre\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "1. Zero\n2. \n   more\n   even|\n3. Bravo",
    "1. Zero\n2. \n   more\n   even\n3. |\n3. Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more\neven", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "9. \n   mo|re\n10. Bravo",
    "9. \n   mo\n10. |re\n10. Bravo",
    [
      ["mo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["mo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- [ ] Zero\n- [ ]\n  mo|re\n  even\n- [ ] Bravo",
    "- [ ] Zero\n- [ ]\n  mo\n- [ ] |re\n  even\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["mo", null, 1, false],
      ["re\neven", null, 1, false],
      ["Bravo", null, 1, false],
    ],
    [
      ["Zero", null, 1, false],
      ["mo", null, 1, false],
      ["Zedre\neven", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "- [ ] Zero\n- [x]\n  more\n  ev|en\n- [ ] Bravo",
    "- [ ] Zero\n- [x]\n  more\n  ev\n- [ ] |en\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["more\nev", null, 1, true],
      ["en", null, 1, false],
      ["Bravo", null, 1, false],
    ],
    [
      ["Zero", null, 1, false],
      ["more\nev", null, 1, true],
      ["Zeden", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "- [ ]\n  |more\n- [ ] Bravo",
    "- [ ] \n- [ ]\n  |more\n- [ ] Bravo",
    [
      ["[ ]", null, 1, null],
      ["more", null, 1, false],
      ["Bravo", null, 1, false],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zedmore", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "- [ ]\n  more|\n- [ ] Bravo",
    "- [ ]\n  more\n- [ ] |\n- [ ] Bravo",
    [
      ["more", null, 1, false],
      ["[ ]", null, 1, null],
      ["Bravo", null, 1, false],
    ],
    [
      ["more", null, 1, false],
      ["Zed", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "> - \n>   mo|re\n> - Bravo",
    "> - \n>   mo\n> - |re\n> - Bravo",
    [
      ["mo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["mo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- \n  mo|re\n  - Kid\n- Bravo",
    "- \n  mo\n- |re\n  - Kid\n- Bravo",
    [
      ["mo", null, 1, null],
      ["re", null, 1, null],
      ["Kid", "re", 2, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["mo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Kid", "Zedre", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- \n  ab |- cd\n- Bravo",
    "- \n  ab \n- |\\- cd\n- Bravo",
    [
      ["ab", null, 1, null],
      ["- cd", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["ab", null, 1, null],
      ["Zed- cd", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key in words that start after an empty marker line splits that item: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(items);
    expect(gfmItems(typeZed(text, caret))).toEqual(typed);
  });
}

// A task's box with words right after it, as `[x]Zed`, is words to GFM, as to the editor, whose
// Enter right after its `]` makes the item the task the box asks for, `[ ]` or `[x]`, with the
// words after the box as its own. So the newline key there puts in the space after which GFM reads
// a task's words, and the caret ends after it, before those words, where the editor's caret
// stands, in a bullet, a numbered item, a quote, among other items, in a sublist whose item goes
// on past a blank line, and before `[]`, which opens no link where no definition names `x`, so
// GFM and the editor read `[x][]` as words. `[X]` asks for no task: the editor splits the words
// there, and so does the key. GFM reads the editor's items after the key (`items`) and after `Zed`
// typed at the caret (`typed`). `|` marks the caret, before the key and after it.
for (const [before, after, items, typed] of [
  ["- [x]|Zed", "- [x] |Zed", [["Zed", null, 1, true]], [["ZedZed", null, 1, true]]],
  ["- [ ]|Zed", "- [ ] |Zed", [["Zed", null, 1, false]], [["ZedZed", null, 1, false]]],
  ["1. [x]|Zed", "1. [x] |Zed", [["Zed", null, 1, true]], [["ZedZed", null, 1, true]]],
  ["> - [ ]|Zed", "> - [ ] |Zed", [["Zed", null, 1, false]], [["ZedZed", null, 1, false]]],
  ["- [x]|[]", "- [x] |[]", [["[]", null, 1, true]], [["Zed[]", null, 1, true]]],
  [
    "- a\n- [x]|Zed\n- b",
    "- a\n- [x] |Zed\n- b",
    [
      ["a", null, 1, null],
      ["Zed", null, 1, true],
      ["b", null, 1, null],
    ],
    [
      ["a", null, 1, null],
      ["ZedZed", null, 1, true],
      ["b", null, 1, null],
    ],
  ],
  [
    "- Zero\n  - [x]|Zed\n\n    more",
    "- Zero\n  - [x] |Zed\n\n    more",
    [
      ["Zero", null, 1, null],
      ["Zed", "Zero", 2, true],
    ],
    [
      ["Zero", null, 1, null],
      ["ZedZed", "Zero", 2, true],
    ],
  ],
  [
    "- [X]|Zed",
    "- [X]\n- |Zed",
    [
      ["[X]", null, 1, null],
      ["Zed", null, 1, null],
    ],
    [
      ["[X]", null, 1, null],
      ["ZedZed", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key right after a task's box that words follow makes the task it asks for: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(items);
    expect(gfmItems(typeZed(text, caret))).toEqual(typed);
  });
}

// A box that opens a link, as in `[x](address)`, `[ ](a)` or `[x][ref]` where a definition names
// `ref`, is the link's words to GFM and the editor, whose Enter right after it splits the item
// after the link, as at the end of any link's words: the editor makes a task only of a box that
// is plain text. So the key puts the new item after the link, with the caret at its start, and the
// link stays whole in the item before. GFM reads the editor's runs, the link's included, after the
// key (`runs`) and after `Zed` typed at the caret (`typed`). `|` marks the caret, before the key
// and after it.
for (const [before, after, runs, typed] of [
  [
    "- [x]|(https://e.com)",
    "- [x](https://e.com)\n- |",
    [
      [null, [["x", "link https://e.com"]]],
      [null, []],
    ],
    [
      [null, [["x", "link https://e.com"]]],
      [null, [["Zed", ""]]],
    ],
  ],
  [
    "- [ ]|(a)",
    "- [ ](a)\n- |",
    [
      [null, [[" ", "link a"]]],
      [null, []],
    ],
    [
      [null, [[" ", "link a"]]],
      [null, [["Zed", ""]]],
    ],
  ],
  [
    "- [x]|[ref]\n\n[ref]: https://e.com",
    "- [x][ref]\n- |\n\n[ref]: https://e.com",
    [
      [null, [["x", "linkReference"]]],
      [null, []],
    ],
    [
      [null, [["x", "linkReference"]]],
      [null, [["Zed", ""]]],
    ],
  ],
] as const) {
  test(`the newline key right after a box that opens a link splits the item after the link: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(itemRuns(text)).toEqual(runs);
    expect(itemRuns(typeZed(text, caret))).toEqual(typed);
  });
}

// Away from a list item's line the newline key is the browser's: in plain text, in code, on a
// paragraph after a list, as one the box reads after a line of markers alone that ends an item's
// words though Dispatch reads it in the item, on the lines of a heading's words in an item, on a
// number that cannot start a list inside a paragraph, and on a bare marker under a paragraph.
for (const [text, caret] of [
  ["Plain text", 10],
  ["# Heading", 9],
  ["```md\n- One", 11],
  ["    - One", 9],
  ["- One\n\nAfter", 12],
  ["- One\n  Two\n  ---", 11],
  ["- \n  Title\n  ---", 10],
  ["- \n  Title\n  ---", 16],
  ["Before\n2. Two", 13],
  ["Before\n- ", 9],
  ["   - [ ]\n\t- -\n      1)\n   b\n      code\n\t1)", 38],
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
// new item, the key continues the sublist, the key on its empty last item moves it out to the
// first level, and the key on it there ends the list. CommonMark reads the second and third items
// under the first.
for (const [first, nested, next, outdented] of [
  ["- One", "- One\n  - Two\n  - Three", "  - ", "- "],
  ["1. One", "1. One\n   1. Two\n   2. Three", "   3. ", "3. "],
  ["- [ ] One", "- [ ] One\n  - [ ] Two\n  - [ ] Three", "  - [ ] ", "- [ ] "],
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
    const lifted = applyNewline(continued ?? "");
    expect(lifted).toBe(`${nested}\n${outdented}`);
    expect(applyNewline(lifted ?? "")).toBe(`${nested}\n\n`);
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
  ["- Alpha\n- \n- Bravo", 10, "- Alpha\n\n\n\n- Bravo", 9],
  ["- ", 2, "", 0],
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
