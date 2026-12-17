/**
 * The newline key at the end of an item that goes on past its line: an empty item's continuation,
 * a padded marker, a wider number that moves the item's later lines and the code and HTML among
 * them, and the lazy lines the new item takes.
 */

import { expect, test } from "bun:test";

import {
  blockValues,
  blockWords,
  firstItem,
  gfmItems,
  gfmTree,
  itemWords,
} from "../../__tests__/markdown-list-items";
import { listBlocks, pressNewline, typeMore, typeZed } from "./textarea-list-fixture";

for (const [family, beforeHead, newMarker, at, innerIndent, numKidIndent, bulKidIndent] of [
  ["bullet-p1", "- Zed", "- ", 5, "     ", "        ", "       "],
  ["bullet-p2", "-  Zed", "- ", 6, "      ", "         ", "        "],
  ["bullet-p3", "-   Zed", "- ", 7, "       ", "          ", "         "],
  ["bullet-p4", "-    Zed", "- ", 8, "        ", "           ", "          "],
  ["numbered-p1", "1. Zed", "2. ", 6, "      ", "         ", "        "],
  ["numbered-p2", "1.  Zed", "2. ", 7, "       ", "          ", "         "],
  ["numbered-p3", "1.   Zed", "2. ", 8, "        ", "           ", "          "],
  ["numbered-p4", "1.    Zed", "2. ", 9, "         ", "            ", "           "],
] as const) {
  for (const [kind, token] of [
    ["num", "2."],
    ["bul", "-"],
  ] as const) {
    for (const [pad, padding] of [
      ["tab", "\t"],
      ["s2", "  "],
      ["s3", "   "],
      ["s4", "    "],
    ] as const) {
      test(`A3-${family}-${kind}-${pad}: Enter keeps the empty item's continuation`, () => {
        const kidIndent = kind === "num" ? numKidIndent : bulKidIndent;
        const before = `${beforeHead}\n\n${innerIndent}${token}${padding}\n${kidIndent}kid`;
        const afterIndent =
          newMarker === "- "
            ? kind === "num"
              ? "     "
              : "    "
            : kind === "num"
              ? "      "
              : "     ";
        const after = `${beforeHead}\n\n${newMarker}${token} \n${afterIndent}kid`;
        expect(pressNewline(before, at)).toEqual({ caret: at + 2 + newMarker.length, text: after });
        expect(gfmItems(before)).toEqual([
          ["Zed", null, 1, null],
          ["kid", "Zed", 2, null],
        ]);
        expect(gfmItems(after)).toEqual([
          ["Zed", null, 1, null],
          ["", null, 1, null],
          ["kid", "", 2, null],
        ]);
        expect(listBlocks(after, "Zed")).toEqual([["Zed"], ["list"]]);
        const inner = firstItem(gfmTree(after), (node) => itemWords(node) === "kid");
        expect(blockWords(inner)).toEqual(["kid"]);
      });
    }
  }
}

for (const [before, after] of [
  ["9. a\n   > p\n         >\tq", "9. a\n10. \n    > p\n          >\tq"],
  ["9. a\n     > p\n           >\tq", "9. a\n10. \n      > p\n            >\tq"],
] as const) {
  test(`the newline key keeps an indented literal quote marker's tab: ${JSON.stringify(before)}`, () => {
    const made = pressNewline(before, 4);
    expect(made).toEqual({ caret: 9, text: after });
    if (made === undefined) throw new Error("The newline key was not taken");
    expect(gfmItems(made.text)).toEqual([
      ["a", null, 1, null],
      ["", null, 1, null],
    ]);
    const item = firstItem(gfmTree(made.text), (node) => itemWords(node) === "");
    const quote = item?.children?.find((node) => node.type === "blockquote");
    expect(blockWords(quote)).toEqual(["p\n>\tq"]);
  });
}

// Right under the new empty marker line of a padded bullet or number, words typed there would
// swallow indented code into their paragraph, so the key changes nothing.
for (const [line, codeIndent] of [
  ["-\tb", "\t    "],
  ["-  b", "\t   "],
  ["-   b", "\t    "],
  ["-    b", "\t\t "],
  ["1.\tb", "\t    "],
  ["1.  b", "\t    "],
  ["1.   b", "\t\t "],
  ["1.    b", "\t\t  "],
] as const) {
  test(`the newline key changes nothing before code that typed words would swallow: ${JSON.stringify(line)}`, () => {
    const before = `${line}\n\n${codeIndent}code`;
    expect(pressNewline(before, line.length)).toEqual({ caret: line.length, text: before });
  });
}

for (const [line, marker, indent, codeIndent, nextIndent, caret, checked] of [
  ["-\tb", "- ", "    ", null, "  ", 7, null],
  ["-  b", "- ", "   ", null, "  ", 8, null],
  ["-   b", "- ", "    ", null, "  ", 9, null],
  ["-    b", "- ", "     ", null, "  ", 10, null],
  ["1.\tb", "2. ", "    ", null, "   ", 9, null],
  ["1.  b", "2. ", "    ", null, "   ", 10, null],
  ["1.   b", "2. ", "     ", null, "   ", 11, null],
  ["1.    b", "2. ", "      ", null, "   ", 12, null],
  ["-\t[x] b", "- [ ] ", "    ", "\t    ", "  ", 15, true],
  ["-  [x] b", "- [ ] ", "   ", "\t   ", "  ", 16, true],
  ["-   [x] b", "- [ ] ", "    ", "\t    ", "  ", 17, true],
  ["-    [x] b", "- [ ] ", "     ", "\t\t ", "  ", 18, true],
] as const) {
  for (const [kind, beforeBlock, afterBlock, value] of [
    ...(codeIndent === null
      ? []
      : [["code", `${codeIndent}code`, `${nextIndent}    code`, "code"]]),
    [
      "fence",
      `${indent}   \`\`\`\n${indent}   \tx\n${indent}   \`\`\``,
      `${nextIndent}   \`\`\`\n${nextIndent}   \tx\n${nextIndent}   \`\`\``,
      "\tx",
    ],
    [
      "html",
      `${indent}<pre>\n${indent}\tx\n${indent}</pre>`,
      `${nextIndent}<pre>\n${nextIndent}\tx\n${nextIndent}</pre>`,
      "<pre>\n\tx\n</pre>",
    ],
  ] as const) {
    test(`the newline key gives a padded marker one space and keeps its ${kind}: ${JSON.stringify(line)}`, () => {
      const before = `${line}\n\n${beforeBlock}`;
      const after = `${line}\n\n${marker}\n${checked === null ? "" : "\n"}${afterBlock}`;
      const made = pressNewline(before, line.length);
      expect(made).toEqual({ caret, text: after });
      if (made === undefined) throw new Error("The newline key was not taken");
      expect(gfmItems(before)).toEqual([["b", null, 1, checked]]);
      expect(gfmItems(made.text)).toEqual([
        ["b", null, 1, checked],
        [checked === null ? "" : "[ ]", null, 1, null],
      ]);
      expect(blockValues(before)).toEqual([value]);
      expect(blockValues(made.text)).toEqual([value]);
      expect(listBlocks(made.text, "b")).toEqual(
        checked === null
          ? [["b"], [kind === "html" ? "html" : "code"]]
          : [["b"], ["[ ]", kind === "html" ? "html" : "code"]]
      );
      if (checked !== null) {
        const typed = typeMore(made.text, made.caret);
        expect(gfmItems(typed)).toEqual([
          ["b", null, 1, true],
          ["More", null, 1, false],
        ]);
        expect(blockValues(typed)).toEqual([value]);
      }
    });
  }
}

for (const [before, after, caret, value, checked, words] of [
  [
    "-   b\n\n    <pre>\n     x\n    </pre>",
    "-   b\n\n- \n  <pre>\n   x\n  </pre>",
    9,
    "<pre>\n x\n</pre>",
    null,
    "b",
  ],
  ["- [ ]\tb\n\n      code", "- [ ]\tb\n\n- [ ] \n\n      code", 15, "code", false, "b"],
  ["- [ ]  b\n\n      code", "- [ ]  b\n\n- [ ] \n\n      code", 16, "code", false, " b"],
] as const) {
  test(`the newline key preserves block bytes after a padded marker: ${JSON.stringify(before)}`, () => {
    const made = pressNewline(before, before.indexOf("\n"));
    expect(made).toEqual({ caret, text: after });
    if (made === undefined) throw new Error("The newline key was not taken");
    expect(gfmItems(before)).toEqual([[words, null, 1, checked]]);
    expect(gfmItems(made.text)).toEqual([
      [words, null, 1, checked],
      [checked === null ? "" : "[ ]", null, 1, null],
    ]);
    expect(blockValues(before)).toEqual([value]);
    expect(blockValues(made.text)).toEqual([value]);
  });
}

// A number wider than the item's moves the new item's content column right by the width it gains,
// so the item's later lines at or past its content column move as far and stay in the new item,
// as they do when the editor's Enter splits the item there. Outside code and HTML such a line's
// whole indent is written as spaces at its old column plus that width, as CommonMark reads only
// its columns: a tab kept there would reach the next tab stop and put `Child` four columns in,
// as code. A line the item reads lazily, less indented, and a blank line stay where they are.
// An empty moved marker gets one space, its content column one past its marker.
// The caret ends after the new item's marker.
for (const [before, after, caret, items] of [
  [
    "9. Nine\n   1. Child",
    "9. Nine\n10. \n    1. Child",
    12,
    [
      ["Nine", null, 1, null],
      ["", null, 1, null],
      ["Child", "", 2, null],
    ],
  ],
  [
    "9. Nine\n   \t- Child",
    "9. Nine\n10. \n     - Child",
    12,
    [
      ["Nine", null, 1, null],
      ["", null, 1, null],
      ["Child", "", 2, null],
    ],
  ],
  [
    "99. Nn\n    - Child",
    "99. Nn\n100. \n     - Child",
    12,
    [
      ["Nn", null, 1, null],
      ["", null, 1, null],
      ["Child", "", 2, null],
    ],
  ],
  [
    "9. Nine\n   more words\n10. Ten",
    "9. Nine\n10. \n    more words\n10. Ten",
    12,
    [
      ["Nine", null, 1, null],
      ["more words", null, 1, null],
      ["Ten", null, 1, null],
    ],
  ],
  [
    "9. Nine\n   1. A\n\n   2. B",
    "9. Nine\n10. \n    1. A\n\n    2. B",
    12,
    [
      ["Nine", null, 1, null],
      ["", null, 1, null],
      ["A", "", 2, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "9. Nine\n   more\nlazy",
    "9. Nine\n10. \n    more\nlazy",
    12,
    [
      ["Nine", null, 1, null],
      ["more\nlazy", null, 1, null],
    ],
  ],
  [
    "9. \n   1. B",
    "9. \n10. \n    1. B",
    8,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "9. Nine\n   -\t",
    "9. Nine\n10. \n    - ",
    12,
    [
      ["Nine", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
    ],
  ],
] as const) {
  test(`the newline key keeps a wider number's later lines in its item: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

// GFM reads `[\t]` as a task's box only where its tab takes one column, so a wider number that
// moves a later line opening an item's words with one would make words a task or a task words.
// The key keeps the box's bytes: where the box was words, a backslash before it keeps them words,
// as the editor escapes them; a `[ ]` box, and a `[\t]` box whose line keeps its column, move as
// they stand. GFM reads the items after the key and after `Zed` typed at its caret.
for (const [before, at, after, caret, items, typed] of [
  [
    "9. a\n   - [\t] b",
    0,
    "9. \n10. a\n    - \\[\t] b",
    8,
    [
      ["", null, 1, null],
      ["a", null, 1, null],
      ["[\t] b", "a", 2, null],
    ],
    [
      ["", null, 1, null],
      ["Zeda", null, 1, null],
      ["[\t] b", "Zeda", 2, null],
    ],
  ],
  [
    "9. a\n   - [\t] b",
    4,
    "9. a\n10. \n    - \\[\t] b",
    9,
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["[\t] b", "", 2, null],
    ],
    [
      ["a", null, 1, null],
      ["Zed", null, 1, null],
      ["[\t] b", "Zed", 2, null],
    ],
  ],
  [
    "9. a\n   - [\t] b\n   - [\t] c",
    0,
    "9. \n10. a\n    - \\[\t] b\n    - \\[\t] c",
    8,
    [
      ["", null, 1, null],
      ["a", null, 1, null],
      ["[\t] b", "a", 2, null],
      ["[\t] c", "a", 2, null],
    ],
    [
      ["", null, 1, null],
      ["Zeda", null, 1, null],
      ["[\t] b", "Zeda", 2, null],
      ["[\t] c", "Zeda", 2, null],
    ],
  ],
  [
    "9. a\n   - [\t] b\n   - [\t] c",
    4,
    "9. a\n10. \n    - \\[\t] b\n    - \\[\t] c",
    9,
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["[\t] b", "", 2, null],
      ["[\t] c", "", 2, null],
    ],
    [
      ["a", null, 1, null],
      ["Zed", null, 1, null],
      ["[\t] b", "Zed", 2, null],
      ["[\t] c", "Zed", 2, null],
    ],
  ],
  [
    "9) a\n   - [\t] b\n   - [\t] c",
    0,
    "9) \n10) a\n    - \\[\t] b\n    - \\[\t] c",
    8,
    [
      ["", null, 1, null],
      ["a", null, 1, null],
      ["[\t] b", "a", 2, null],
      ["[\t] c", "a", 2, null],
    ],
    [
      ["", null, 1, null],
      ["Zeda", null, 1, null],
      ["[\t] b", "Zeda", 2, null],
      ["[\t] c", "Zeda", 2, null],
    ],
  ],
  [
    "> 999. a\n>      - [\t] b\n>      - [\t] c",
    2,
    "> 999. \n> 1000. a\n>       - \\[\t] b\n>       - \\[\t] c",
    16,
    [
      ["", null, 1, null],
      ["a", null, 1, null],
      ["[\t] b", "a", 2, null],
      ["[\t] c", "a", 2, null],
    ],
    [
      ["", null, 1, null],
      ["Zeda", null, 1, null],
      ["[\t] b", "Zeda", 2, null],
      ["[\t] c", "Zeda", 2, null],
    ],
  ],
  [
    "99. a\n    - [ ] b",
    0,
    "99. \n100. a\n     - [ ] b",
    10,
    [
      ["", null, 1, null],
      ["a", null, 1, null],
      ["b", "a", 2, false],
    ],
    [
      ["", null, 1, null],
      ["Zeda", null, 1, null],
      ["b", "Zeda", 2, false],
    ],
  ],
  [
    "- a\n  - [\t] b",
    0,
    "- \n- a\n  - [\t] b",
    5,
    [
      ["", null, 1, null],
      ["a", null, 1, null],
      ["[\t] b", "a", 2, null],
    ],
    [
      ["", null, 1, null],
      ["Zeda", null, 1, null],
      ["[\t] b", "Zeda", 2, null],
    ],
  ],
] as const) {
  test(`the newline key keeps the reading of a tab box a wider number moves: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// Where the move would make a `[\t]` task's box words, no form keeps the task with the box's bytes,
// which the key keeps, so the key changes nothing.
for (const [before, at] of [
  ["99. a\n    - [\t] b", 0],
  ["99. a\n    - [\t] b", 5],
] as const) {
  test(`the newline key changes nothing where a wider number would make a tab box's task words: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret: at, text: before });
  });
}

// A line of only spaces or tabs inside code, or inside an HTML block that a blank line does not
// end, as a `<pre>`, is a line of that block: its columns past the block's column are the block's.
// So where a wider number moves the item's later lines right, that line moves with the block's
// other lines. Each line whose indent is the block's content keeps every byte past the block's own
// column, which CommonMark strips: the column of its opening fence for each line of fenced code
// between its fences, and the item's content column for each line of an HTML block after its
// first. A tab past that column stays a tab, a tab that the column cuts through keeps its columns
// past it as spaces, and the columns before it are written as spaces at their new place, so the
// block keeps its code or HTML. The opening and the closing fence, and an HTML block's first line,
// hold none of the block's content in their indent: each gets its whole indent written as spaces.
// A line of only spaces or tabs anywhere else, one that ends a `<div>` block included, is a blank
// line and stays as it is. On each later line, the columns after each marker and each quote's
// `>`, up to the next of them or to where the content of the line's block starts, are written as
// spaces of their old width, so the content keeps its place against them and a wider number moves
// it as far as the marker: in code and HTML that content starts at the block's column, so a tab
// that column cuts through keeps its columns past it as spaces, a whole tab past it stays a tab,
// and a quote's blank line inside a fence keeps the code's columns. A tab after a task's box is
// past them and stays. A split inside the words, before `at`, and one at their end move the
// later lines alike; the caret ends after the new item's marker.
for (const [before, at, after, caret, values, blocks] of [
  [
    "9. Alpha\n\n   ```\n   x\n      \n   ```",
    "pha",
    "9. Al\n10. pha\n\n    ```\n    x\n       \n    ```",
    10,
    ["x\n   "],
    [["Al"], ["pha", "code"]],
  ],
  [
    "9. Alpha\n\n   ```\n   x\n      \n   ```",
    "\n",
    "9. Alpha\n\n10. \n    ```\n    x\n       \n    ```",
    14,
    ["x\n   "],
    [["Alpha"], ["code"]],
  ],
  [
    "9. Alpha\n\n   <pre>\n   x\n      \n   </pre>",
    "pha",
    "9. Al\n10. pha\n\n    <pre>\n    x\n       \n    </pre>",
    10,
    ["<pre>\nx\n   \n</pre>"],
    [["Al"], ["pha", "html"]],
  ],
  [
    "9. Alpha\n\n   <pre>\n   x\n      \n   </pre>",
    "\n",
    "9. Alpha\n\n10. \n    <pre>\n    x\n       \n    </pre>",
    14,
    ["<pre>\nx\n   \n</pre>"],
    [["Alpha"], ["html"]],
  ],
  [
    "9. Alpha\n\n   ```\n   x\n\t\n   ```",
    "pha",
    "9. Al\n10. pha\n\n    ```\n    x\n     \n    ```",
    10,
    ["x\n "],
    [["Al"], ["pha", "code"]],
  ],
  [
    "9. Alpha\n\n   ```\n   x\n   \t\n   ```",
    "pha",
    "9. Al\n10. pha\n\n    ```\n    x\n    \t\n    ```",
    10,
    ["x\n\t"],
    [["Al"], ["pha", "code"]],
  ],
  [
    "9. Alpha\n\n   ```\n   \tx\n   ```",
    "pha",
    "9. Al\n10. pha\n\n    ```\n    \tx\n    ```",
    10,
    ["\tx"],
    [["Al"], ["pha", "code"]],
  ],
  [
    "9. Alpha\n\n   ```\n   x\n   \t```",
    "\n",
    "9. Alpha\n\n10. \n    ```\n    x\n     ```",
    14,
    ["x"],
    [["Alpha"], ["code"]],
  ],
  [
    "9. a\n\t- c\n\t\t- d\n\n\t\t  ```\n\t\t  x\n\t\t  ```",
    "\n",
    "9. a\n10. \n     - c\n         - d\n\n           ```\n           x\n           ```",
    9,
    ["x"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n     ```\n   \tx\n     ```",
    "\n",
    "9. a\n10. \n      ```\n     x\n      ```",
    9,
    ["x"],
    [["a"], ["code"]],
  ],
  [
    "> 9. Alpha\n>\n>    ```\n>    x\n>       \n>    ```",
    "pha",
    "> 9. Al\n> 10. pha\n>\n>     ```\n>     x\n>        \n>     ```",
    14,
    ["x\n   "],
    [["Al"], ["pha", "code"]],
  ],
  [
    "9. Alpha\n \t \n   more",
    "pha",
    "9. Al\n10. pha\n \t \n    more",
    10,
    [],
    [["Al"], ["pha", "more"]],
  ],
  [
    "9. Alpha\n\n   <div>\n   x\n      \n   more",
    "pha",
    "9. Al\n10. pha\n\n    <div>\n    x\n      \n    more",
    10,
    ["<div>\nx"],
    [["Al"], ["pha", "html", "more"]],
  ],
  [
    "9. a\n   -\tb\n\n\t\t    code",
    "\n",
    "9. a\n10. \n    -    b\n\n             code",
    9,
    ["code"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   -\tb\n\n\t\t<pre>\n\t\t\tx\n\t\t</pre>",
    "\n",
    "9. a\n10. \n    -    b\n\n         <pre>\n         \tx\n         </pre>",
    9,
    ["<pre>\n\tx\n</pre>"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   -\tb\n\n\t\t<div>\n\t\tx\n\t\t</div>",
    "\n",
    "9. a\n10. \n    -    b\n\n         <div>\n         x\n         </div>",
    9,
    ["<div>\nx\n</div>"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   -\tb\n\n\t\t   ```\n\t\t   x\n\t\t   ```",
    "\n",
    "9. a\n10. \n    -    b\n\n            ```\n            x\n            ```",
    9,
    ["x"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   -\tb\n\t\t```\n\t\tx\n\t\t```",
    "\n",
    "9. a\n10. \n    -    b\n         ```\n         x\n         ```",
    9,
    ["x"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   - -\tb\n\n\t\t    code",
    "\n",
    "9. a\n10. \n    - -  b\n\n             code",
    9,
    ["code"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   - [x]\tb\n\n\t\t    code",
    "\n",
    "9. a\n10. \n    - [x]\tb\n\n             code",
    9,
    ["   code"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   -\t    code",
    "\n",
    "9. a\n10. \n    -        code",
    9,
    ["   code"],
    [["a"], ["list"]],
  ],
  ["9. a\n   -\t    ```", "\n", "9. a\n10. \n    -        ```", 9, ["   ```"], [["a"], ["list"]]],
  ["9. a\n   -\t\tcode", "\n", "9. a\n10. \n    -        code", 9, ["   code"], [["a"], ["list"]]],
  [
    "9. a\n   -\t\t\tcode",
    "\n",
    "9. a\n10. \n    -        \tcode",
    9,
    ["   \tcode"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   - \tb\n\n\t\t    code",
    "\n",
    "9. a\n10. \n    -    b\n\n             code",
    9,
    ["code"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   -\t    \tcode",
    "\n",
    "9. a\n10. \n    -        \tcode",
    9,
    ["   \tcode"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   -\t```\n\t\t\tx\n\t\t```",
    "\n",
    "9. a\n10. \n    -    ```\n         \tx\n         ```",
    9,
    ["\tx"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   -\t<pre>\n\t\t\tx\n\t\t</pre>",
    "\n",
    "9. a\n10. \n    -    <pre>\n         \tx\n         </pre>",
    9,
    ["<pre>\n\tx\n</pre>"],
    [["a"], ["list"]],
  ],
  [
    "9. a\n   >\t    code",
    "\n",
    "9. a\n10. \n    >        code",
    9,
    ["   code"],
    [["a"], ["blockquote"]],
  ],
  ["9. a\n   > -\tb", "\n", "9. a\n10. \n    > -  b", 9, [], [["a"], ["blockquote"]]],
  [
    "9. a\n   > ```\n   > x\n   >\t\n   > y\n   > ```",
    "\n",
    "9. a\n10. \n    > ```\n    > x\n    >    \n    > y\n    > ```",
    9,
    ["x\n   \ny"],
    [["a"], ["blockquote"]],
  ],
] as const) {
  test(`the newline key keeps the code and HTML of the later lines a wider number moves: ${JSON.stringify(before)} split before ${JSON.stringify(at)}`, () => {
    expect(pressNewline(before, before.indexOf(at))).toEqual({ caret, text: after });
    expect(blockValues(before)).toEqual(values);
    expect(blockValues(after)).toEqual(values);
    expect(listBlocks(after, blocks[0][0])).toEqual(blocks);
  });
}

// An HTML block's first line holds none of its HTML in its indent: that indent is written as
// spaces at its old column plus a wider number's width, so the block stays an HTML block, where a
// tab kept there would reach the next tab stop and make it indented code. The HTML's value keeps
// that line's own indent past the item's content column, a space where it was a tab.
test("the newline key keeps an HTML block whose first line holds a tab an HTML block", () => {
  const before = "9. a\n   \t<pre>\n   x\n   </pre>";
  const after = "9. a\n10. \n     <pre>\n    x\n    </pre>";
  expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret: 9, text: after });
  expect(blockValues(before)).toEqual(["\t<pre>\nx\n</pre>"]);
  expect(blockValues(after)).toEqual([" <pre>\nx\n</pre>"]);
  expect(listBlocks(after, "a")).toEqual([["a"], ["html"]]);
});

// The lines an item reads lazily right after its marker line, left of its content column or short
// of its quotes, would fall out of the list after the new item's marker line, which holds no
// words. So the newline key moves them to the item's content column, a wider number's shift
// included, inside the item's quotes. Once a line at the content column opens the new item's
// paragraph, the lazy lines after it continue that paragraph and stay. GFM reads the items the
// editor's Enter makes at the same place, though the editor writes the paragraph's line breaks
// as spaces. The caret ends after the new item's marker.
for (const [before, after, caret, items] of [
  [
    "- One\nlazy",
    "- One\n- \n  lazy",
    8,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "9. Nine\nlazy",
    "9. Nine\n10. \n    lazy",
    12,
    [
      ["Nine", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "- One\nlazy\nmore",
    "- One\n- \n  lazy\n  more",
    8,
    [
      ["One", null, 1, null],
      ["lazy\nmore", null, 1, null],
    ],
  ],
  [
    "- One\nlazy\n  more\nlast",
    "- One\n- \n  lazy\n  more\nlast",
    8,
    [
      ["One", null, 1, null],
      ["lazy\nmore\nlast", null, 1, null],
    ],
  ],
  [
    "> - One\n> lazy",
    "> - One\n> - \n>   lazy",
    12,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "> - One\nlazy",
    "> - One\n> - \n>   lazy",
    12,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    ">- One\nlazy",
    ">- One\n>- \n>   lazy",
    10,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "> > - One\n> lazy",
    "> > - One\n> > - \n> >   lazy",
    16,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key's new item takes the item's lazy lines: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

// A tab between a later item's marker and its task's box is padding: a wider number moves that
// line and writes the tab as spaces of its width, so the task's content column, and the code under
// it, move as far. The tab after the box is GFM's one separator before the task's words, past the
// padding, so it stays a tab and the task keeps its state and words.
for (const [box, checked] of [
  ["[ ]", false],
  ["[x]", true],
] as const) {
  test(`the newline key keeps ${box}'s tab separator when moving its marker's padding`, () => {
    const before = `9. a\n   -\t${box}\tb\n\n\t\t    code`;
    const after = `9. a\n10. \n    -    ${box}\tb\n\n             code`;
    const made = pressNewline(before, 4);
    expect(made).toEqual({ caret: 9, text: after });
    if (made === undefined) throw new Error("The newline key was not taken");
    expect(gfmItems(made.text)).toEqual([
      ["a", null, 1, null],
      ["", null, 1, null],
      ["b", "", 2, checked],
    ]);
    expect(blockValues(before)).toEqual(["code"]);
    expect(blockValues(made.text)).toEqual(["code"]);
  });
}
