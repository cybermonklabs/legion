/**
 * The blocks the newline key keeps around the item it splits: code and HTML keep their values, the
 * key changes nothing where its text or the words typed after it would change a later block, and
 * it writes the indent and padding of the new marker line as spaces of their width.
 */

import { expect, test } from "bun:test";

import {
  blockValues,
  codeValues,
  commonMarkTree,
  gfmItems,
  tablesTree,
} from "../../__tests__/markdown-list-items";
import { itemRuns, listBlocks, pressNewline, typeZed } from "./textarea-list-fixture";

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
    expect(tablesTree(made.text).children).toMatchObject([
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

// The newline key writes the columns after each quote's `>` on a line it writes as spaces of their
// width, so the new marker line holds no tab copied from the split item's line, which keeps its
// own: at the start of the words the line the key writes is the new empty item's, above it, also
// inside two quotes. Right under a paragraph's line, where the empty marker would be more of its
// words, a blank line goes before the new marker line.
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
      const root = commonMarkTree(made.text);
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
