/**
 * The newline key at the end of an item that goes on past its line: a wider number, lazy lines,
 * blank lines after the marker line, a sublist after them that the new item's line takes, the
 * blocks after that sublist, a marker in code, and the new item after a task.
 */

import { expect, spyOn, test } from "bun:test";
import * as markdown from "mdast-util-from-markdown";

import {
  blockValues,
  blockWords,
  firstItem,
  gfmItems,
  gfmTree,
  itemWords,
} from "../../__tests__/markdown-list-items";
import { listBlocks, pressNewline, typeMore } from "./textarea-list-fixture";
import { listTypingEdit } from "./textarea-list-typing";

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

for (const [before, after, items, typed] of [
  [
    "- [ ]\tb",
    "- [ ]\tb\n- [ ] ",
    [
      ["b", null, 1, false],
      ["[ ]", null, 1, null],
    ],
    [
      ["b", null, 1, false],
      ["More", null, 1, false],
    ],
  ],
  [
    "- [x]\tb\n- c",
    "- [x]\tb\n- [ ] \n- c",
    [
      ["b", null, 1, true],
      ["[ ]", null, 1, null],
      ["c", null, 1, null],
    ],
    [
      ["b", null, 1, true],
      ["More", null, 1, false],
      ["c", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key writes a new empty task as its box and one space: ${JSON.stringify(before)}`, () => {
    const made = pressNewline(before, before.indexOf("b") + 1);
    expect(made).toEqual({ caret: 14, text: after });
    if (made === undefined) throw new Error("The newline key was not taken");
    expect(gfmItems(made.text)).toEqual(items);
    expect(gfmItems(typeMore(made.text, made.caret))).toEqual(typed);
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

// A marker that ends its line before a blank line starts an empty item, which holds none of what
// follows. So where blank lines follow an item's marker line and the item goes on after them, in a
// later paragraph or a child list, the newline key puts the new item's marker line after the blank
// lines, right before that content, and the new item holds it, as it does after the editor's Enter
// at the same place. A wider number still moves the content right. A task's new item gets an empty
// box and a blank line after it, so its empty first paragraph stays apart from the later content.
// An item that ends at the blank line, and one that goes on before it, get the new marker line
// right after their own line. The caret ends after the new item's marker or box.
for (const [before, after, caret, items] of [
  [
    "1. One\n\n   More of one\n2. Two",
    "1. One\n\n2. \n   More of one\n2. Two",
    11,
    [
      ["One", null, 1, null],
      ["More of one", null, 1, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "- One\n\n  - Kid\n- Two",
    "- One\n\n- \n  - Kid\n- Two",
    9,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "9. Nine\n\n   More\n10. Ten",
    "9. Nine\n\n10. \n    More\n10. Ten",
    13,
    [
      ["Nine", null, 1, null],
      ["More", null, 1, null],
      ["Ten", null, 1, null],
    ],
  ],
  [
    "> - One\n>\n>   More\n> - Two",
    "> - One\n>\n> - \n>   More\n> - Two",
    14,
    [
      ["One", null, 1, null],
      ["More", null, 1, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "- One\n\n\n  More\n- Two",
    "- One\n\n\n- \n  More\n- Two",
    10,
    [
      ["One", null, 1, null],
      ["More", null, 1, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "- [ ] One\n\n  More\n- [ ] Two",
    "- [ ] One\n\n- [ ] \n\n  More\n- [ ] Two",
    17,
    [
      ["One", null, 1, false],
      ["[ ]", null, 1, null],
      ["Two", null, 1, false],
    ],
  ],
  [
    "- One\n\nAfter",
    "- One\n- \n\nAfter",
    8,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
    ],
  ],
  [
    "- One\n  - Kid\n\n  More\n- Two",
    "- One\n- \n  - Kid\n\n  More\n- Two",
    8,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Two", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key puts the new item's marker line after the blank lines its item goes on after: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

// So it does at the end of the last line of the item's paragraph, a later line of its words: the
// new item's marker line goes after the blank lines, right before the later paragraph, which the
// new item holds.
test("the newline key at the end of a paragraph's later line puts the new marker line after the blank lines", () => {
  const before = "- Zero\n- Alpha\n  more\n  even\n\n  Para\n- Bravo";
  const after = "- Zero\n- Alpha\n  more\n  even\n\n- \n  Para\n- Bravo";
  expect(pressNewline(before, before.indexOf("even") + "even".length)).toEqual({
    caret: after.indexOf("- \n") + 2,
    text: after,
  });
  expect(gfmItems(after)).toEqual([
    ["Zero", null, 1, null],
    ["Alpha\nmore\neven", null, 1, null],
    ["Para", null, 1, null],
    ["Bravo", null, 1, null],
  ]);
});

// Where the content an item goes on with after blank lines is a sublist whose first item cannot
// interrupt a paragraph, an empty item or one numbered other than 1, a new marker line of its own
// right before that sublist would read its first item as more of the words typed on it. So the
// newline key at the end of the item's words leaves the blank lines where they are and writes the
// new marker on the sublist's first line, with that first item's marker after it, right after the
// new marker and its one space, at the new item's content column, as the document service writes
// the editor's new item, an empty paragraph and the sublist, with the sublist on the marker's
// line. The blank lines are no line the key writes, so they keep their bytes. The sublist's other
// lines move as far as its first marker, so an item of the sublist keeps its own sublist, and a
// sublist that stood five columns or more past the new marker comes to its content column rather
// than reading as code. Each later item of the sublist goes to that column too, as Shift+Tab moves
// the items it adopts, wherever it was written, further left or right of the first, so it stays
// in the sublist. Right after the key GFM reads the new item holding the sublist (`items`). The
// caret ends before the inner marker, at the start of the new item's words, and once `More` is
// typed there (`listTypingEdit`) More holds the sublist (`typed`). A task's new item is the next
// table's.
for (const [before, after, caret, items, typed] of [
  [
    "- Alpha\n- Zed\n\n  - \n- Charlie",
    "- Alpha\n- Zed\n\n- - \n- Charlie",
    17,
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n- Zed\n\n  2. Kid\n- Charlie",
    "- Alpha\n- Zed\n\n- 2. Kid\n- Charlie",
    17,
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["Kid", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "> - Zed\n>\n>   - \n> - Charlie",
    "> - Zed\n>\n> - - \n> - Charlie",
    14,
    [
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "9. Zed\n\n   2. Kid\n10. Charlie",
    "9. Zed\n\n10. 2. Kid\n10. Charlie",
    12,
    [
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["Kid", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n- \n- Zed\n\n  - \n- Charlie",
    "- Alpha\n- \n- Zed\n\n- - \n- Charlie",
    20,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "1. Alpha\n2. \n3. Zed\n\n   1. \n4. Charlie",
    "1. Alpha\n2. \n3. Zed\n\n4. 1. \n4. Charlie",
    24,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "> - Alpha\n> - \n> - Zed\n>\n>   - \n> - Charlie",
    "> - Alpha\n> - \n> - Zed\n>\n> - - \n> - Charlie",
    29,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "-  Zed\n\n      - \n- Charlie",
    "-  Zed\n\n- - \n- Charlie",
    10,
    [
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "-  Zed\n\n      2. Kid\n         - Deep\n- Charlie",
    "-  Zed\n\n- 2. Kid\n     - Deep\n- Charlie",
    10,
    [
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Deep", "Kid", 3, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["Kid", "More", 2, null],
      ["Deep", "Kid", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "> -  Zed\n>\n>       2. Kid\n>          - Deep\n> - Charlie",
    "> -  Zed\n>\n> - 2. Kid\n>      - Deep\n> - Charlie",
    15,
    [
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Deep", "Kid", 3, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["Kid", "More", 2, null],
      ["Deep", "Kid", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "9.   Zed\n\n        2. Kid\n           - Deep\n10. Charlie",
    "9.   Zed\n\n10. 2. Kid\n       - Deep\n10. Charlie",
    14,
    [
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Deep", "Kid", 3, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["Kid", "More", 2, null],
      ["Deep", "Kid", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Zed\n\n    2. Kid\n   3. Next\n- Charlie",
    "- Zed\n\n- 2. Kid\n  3. Next\n- Charlie",
    9,
    [
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Next", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["Kid", "More", 2, null],
      ["Next", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "9. Zed\n\n      2. Kid\n     3. Next\n10. Charlie",
    "9. Zed\n\n10. 2. Kid\n    3. Next\n10. Charlie",
    12,
    [
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Next", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["Kid", "More", 2, null],
      ["Next", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "-  Zed\n\n      2. Kid\n     3. Next\n- Charlie",
    "-  Zed\n\n- 2. Kid\n  3. Next\n- Charlie",
    10,
    [
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Next", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      ["Kid", "More", 2, null],
      ["Next", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n\n  Zed\n\n  2. Kid\n- Charlie",
    "- Alpha\n\n  Zed\n\n- 2. Kid\n- Charlie",
    18,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["More", null, 1, null],
      ["Kid", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "* Alpha\n  *\n\n    Zed\n\n    *\n* Charlie\n",
    "* Alpha\n  *\n\n    Zed\n\n* * \n* Charlie\n",
    24,
    [
      ["Alpha\n*", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha\n*", null, 1, null],
      ["More", null, 1, null],
      ["", "More", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key puts the first marker of a sublist after blank lines on the new item's line, when that item cannot interrupt a paragraph: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("Zed") + 3)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(listTypingEdit(after, caret, "More")).toBeDefined();
    expect(gfmItems(typeMore(after, caret))).toEqual(typed);
  });
}

// Putting the first sublist marker on the new item's line moves that item's later lines with its
// content column (`shiftLines`), so its fenced code keeps a spaces-only line, and a tab past that
// column stays a tab. A tab after that marker is written as spaces of its width, so the item's
// content column moves as far as the marker and its code keeps its value.
for (const [before, after, code] of [
  [
    "-  Zed\n\n      2. Kid\n\n         ```\n         x\n             \n         ```\n- Charlie",
    "-  Zed\n\n- 2. Kid\n\n     ```\n     x\n         \n     ```\n- Charlie",
    "x\n    ",
  ],
  [
    "-  Zed\n\n      2. Kid\n\n         ```\n         \tx\n         ```\n- Charlie",
    "-  Zed\n\n- 2. Kid\n\n     ```\n     \tx\n     ```\n- Charlie",
    "\tx",
  ],
  ["-  Zed\n\n      2.\tKid\n\n\t\t\t\tcode", "-  Zed\n\n- 2.    Kid\n\n            code", "code"],
] as const) {
  test(`the newline key keeps the code of a sublist's first item when moving its marker: ${JSON.stringify(before)}`, () => {
    const made = pressNewline(before, before.indexOf("Zed") + 3);
    expect(made).toEqual({ caret: 10, text: after });
    if (made === undefined) throw new Error("The newline key was not taken");
    for (const text of [before, made.text]) {
      const kid = firstItem(gfmTree(text), (item) => itemWords(item) === "Kid");
      expect(kid?.children?.find((block) => block.type === "code")?.value).toBe(code);
    }
  });
}

// A tab before the sublist's first marker can reach past the split item's content column, where
// it holds columns of its own before the marker. The new marker takes the place of the whole
// indent, those columns included, so the joined marker stands right after the new marker and
// each later item of the sublist comes to the same column, as Bravo does.
for (const [before, at, after, caret] of [
  ["- Alpha\n\n\t- \n\t- Bravo\n- Charlie", 7, "- Alpha\n\n- - \n  - Bravo\n- Charlie", 11],
  [
    "9. a\n\n\t- \n\t- c\n\t\t- d\n\n\t\t  ```\n\t\t  x\n\t\t  ```",
    4,
    "9. a\n\n10. - \n\t- c\n\t\t- d\n\n\t\t  ```\n\t\t  x\n\t\t  ```",
    10,
  ],
  [
    "> 1. Alpha\n>\n> \t\t1. \n> \t\t2. Bravo\n> \t\t\t1. Charlie\n> 2. Delta",
    10,
    "> 1. Alpha\n>\n> 2. 1. \n>    2. Bravo\n>        1. Charlie\n> 2. Delta",
    18,
  ],
] as const) {
  test(`the newline key writes no column of a tab before a sublist's first marker that it joins: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
  });
}

// Where the join fails a check, as where it would put `<div>` inside the joined item, the new
// marker goes on a line of its own, right above the sublist, after the source blank lines, and
// the sublist's lines move as every block the split moves into the new item does: by the new
// item's content column less the split item's. The caret ends at the end of the new marker line.
for (const [before, at, after, caret] of [
  [
    "* a\n*  b\n\n\n     - \n         - [ ] t\n      <div>\n- [ ] t",
    8,
    "* a\n*  b\n\n\n* \n    - \n        - [ ] t\n     <div>\n- [ ] t",
    13,
  ],
  ["> 1. a b\n>\n>\n>     2. - \n>   \t-", 8, "> 1. a b\n>\n>\n> 2. \n>     2. - \n>   \t-", 18],
] as const) {
  test(`the newline key puts the new marker on a line of its own where the join fails a check: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
  });
}

// The join and the own-line form count among the key's four forms, so a key that writes the
// own-line form after a failing join still reads at most nine whole texts: the text before the
// key, each form it tries and each word it types. A fresh last item keeps the box's readings of
// an earlier text out of the count.
test("the newline key that writes the own-line form after a failing join reads at most nine whole texts", () => {
  const last = `- [ ] t ${crypto.randomUUID()}`;
  const before = `* a\n*  b\n\n\n     - \n         - [ ] t\n      <div>\n${last}`;
  const read = spyOn(markdown, "fromMarkdown");
  try {
    expect(pressNewline(before, 8)).toEqual({
      caret: 13,
      text: `* a\n*  b\n\n\n* \n    - \n        - [ ] t\n     <div>\n${last}`,
    });
    const whole = read.mock.calls.filter(([value]) => String(value).length > before.length / 2);
    expect(whole.length).toBeGreaterThan(0);
    expect(whole.length).toBeLessThanOrEqual(9);
  } finally {
    read.mockRestore();
  }
});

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

// The blocks an item holds after such a sublist, at its content column, stay where they are, but
// for the move a wider number gives the item's later lines, so they stay in the new item, after
// the sublist, whatever column the sublist stood at: the inner marker stands at the new item's
// content column, the item's own. A lazy line of the sublist, more of its item's words, moves
// as far as its blanks allow and stays more of them. Right after the key GFM reads the new item
// holding the sublist, whose item's words are `inner`, and then Para, with Charlie in the same
// list, and once `More` is typed at the caret (`listTypingEdit`) More holds both.
for (const [before, after, caret, inner] of [
  ["- Zed\n\n  - \n\n  Para\n- Charlie", "- Zed\n\n- - \n\n  Para\n- Charlie", 9, ""],
  ["- Zed\n\n    - \n\n  Para\n- Charlie", "- Zed\n\n- - \n\n  Para\n- Charlie", 9, ""],
  ["-  Zed\n\n      - \n\n   Para\n- Charlie", "-  Zed\n\n- - \n\n  Para\n- Charlie", 10, ""],
  [
    "> - Zed\n>\n>     - \n>\n>   Para\n> - Charlie",
    "> - Zed\n>\n> - - \n>\n>   Para\n> - Charlie",
    14,
    "",
  ],
  [
    "9. Zed\n\n     - \n\n   Para\n10. Charlie",
    "9. Zed\n\n10. - \n\n    Para\n10. Charlie",
    12,
    "",
  ],
  [
    "- Zed\n\n    2. Kid\nlazy\n\n  Para\n- Charlie",
    "- Zed\n\n- 2. Kid\nlazy\n\n  Para\n- Charlie",
    9,
    "Kid\nlazy",
  ],
  [
    "> - Zed\n>\n>     2. Kid\nlazy\n>\n>   Para\n> - Charlie",
    "> - Zed\n>\n> - 2. Kid\nlazy\n>\n>   Para\n> - Charlie",
    14,
    "Kid\nlazy",
  ],
] as const) {
  test(`the newline key keeps the blocks after a sublist it puts on the new item's line in the new item: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("Zed") + 3)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual([
      ["Zed", null, 1, null],
      ["", null, 1, null],
      [inner, "", 2, null],
      ["Charlie", null, 1, null],
    ]);
    expect(listBlocks(after, "Charlie")).toEqual([["Zed"], ["list", "Para"], ["Charlie"]]);
    expect(listTypingEdit(after, caret, "More")).toBeDefined();
    const typed = typeMore(after, caret);
    expect(gfmItems(typed)).toEqual([
      ["Zed", null, 1, null],
      ["More", null, 1, null],
      [inner, "More", 2, null],
      ["Charlie", null, 1, null],
    ]);
    expect(listBlocks(typed, "Charlie")).toEqual([["Zed"], ["More", "list", "Para"], ["Charlie"]]);
  });
}

// A line can look like a sublist's first marker after blank lines without being one, as in code
// the item opens with. CommonMark reads no list there. The item's marker line is the opening fence
// of that code, which is no list item line, so the newline key there is the browser's own and
// joins nothing, as it is on the line in the code that looks like a marker.
test("the newline key joins no marker that stands in code", () => {
  const text = "- ```\n\n  - \n  ```\n- Charlie";
  expect(pressNewline(text, 5)).toBeUndefined();
  expect(pressNewline(text, text.indexOf("  - ") + 4)).toBeUndefined();
});

// After a task, the new item gets an empty box, which would make a sublist's marker after it on
// its line words. So there the newline key at the end of the item's words leaves the blank lines
// where they are and puts the new marker line, with its empty box, after them, with a blank line
// between it and the sublist, as it does before any other content its item goes on with after
// blank lines. The box gives the new item content, so it goes on past that blank line and holds
// the sublist: GFM reads a box alone as the item's words, `[ ]`, the empty task the editor holds
// (`items`). The caret ends after the box, where `More` typed is the browser's own typing, and
// More is a task that holds the sublist (`typed`), as the editor's More typed there is.
for (const [before, after, caret, items, typed] of [
  [
    "- [x] Zed\n\n  2. Kid\n- [ ] Charlie",
    "- [x] Zed\n\n- [ ] \n\n  2. Kid\n- [ ] Charlie",
    17,
    [
      ["Zed", null, 1, true],
      ["[ ]", null, 1, null],
      ["Kid", "[ ]", 2, null],
      ["Charlie", null, 1, false],
    ],
    [
      ["Zed", null, 1, true],
      ["More", null, 1, false],
      ["Kid", "More", 2, null],
      ["Charlie", null, 1, false],
    ],
  ],
  [
    "- [ ] Alpha\n- [ ] \n- [ ] Zed\n\n  - \n- [ ] Charlie",
    "- [ ] Alpha\n- [ ] \n- [ ] Zed\n\n- [ ] \n\n  - \n- [ ] Charlie",
    36,
    [
      ["Alpha", null, 1, false],
      ["[ ]", null, 1, null],
      ["Zed", null, 1, false],
      ["[ ]", null, 1, null],
      ["", "[ ]", 2, null],
      ["Charlie", null, 1, false],
    ],
    [
      ["Alpha", null, 1, false],
      ["[ ]", null, 1, null],
      ["Zed", null, 1, false],
      ["More", null, 1, false],
      ["", "More", 2, null],
      ["Charlie", null, 1, false],
    ],
  ],
  [
    "> - [ ] Zed\n>\n>   - \n> - [ ] Charlie",
    "> - [ ] Zed\n>\n> - [ ] \n>\n>   - \n> - [ ] Charlie",
    22,
    [
      ["Zed", null, 1, false],
      ["[ ]", null, 1, null],
      ["", "[ ]", 2, null],
      ["Charlie", null, 1, false],
    ],
    [
      ["Zed", null, 1, false],
      ["More", null, 1, false],
      ["", "More", 2, null],
      ["Charlie", null, 1, false],
    ],
  ],
  [
    "9. [x] Zed\n\n   - \n10. [ ] Charlie",
    "9. [x] Zed\n\n10. [ ] \n\n    - \n10. [ ] Charlie",
    20,
    [
      ["Zed", null, 1, true],
      ["[ ]", null, 1, null],
      ["", "[ ]", 2, null],
      ["Charlie", null, 1, false],
    ],
    [
      ["Zed", null, 1, true],
      ["More", null, 1, false],
      ["", "More", 2, null],
      ["Charlie", null, 1, false],
    ],
  ],
  [
    "- Alpha\n  - [x] Zed\n\n    1) \n- Charlie",
    "- Alpha\n  - [x] Zed\n\n  - [ ] \n\n    1) \n- Charlie",
    29,
    [
      ["Alpha", null, 1, null],
      ["Zed", "Alpha", 2, true],
      ["[ ]", "Alpha", 2, null],
      ["", "[ ]", 3, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zed", "Alpha", 2, true],
      ["More", "Alpha", 2, false],
      ["", "More", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key after a task puts the new item's box after the blank lines before a sublist that cannot interrupt a paragraph: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("Zed") + 3)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(listTypingEdit(after, caret, "More")).toBeUndefined();
    expect(gfmItems(typeMore(after, caret))).toEqual(typed);
  });
}

// With the caret at the end of an item's words that blank lines and such a sublist follow, the
// source blank lines keep their bytes above the new marker line, a task's new box line included.
for (const [before, at, after, caret] of [
  ["- Alpha\n- Echo\n\n  - \n- Charlie", 14, "- Alpha\n- Echo\n\n- - \n- Charlie", 18],
  ["- Alpha\n- Echo\n\n  2. Kid\n- Charlie", 14, "- Alpha\n- Echo\n\n- 2. Kid\n- Charlie", 18],
  ["9. Echo\n\n   2. Kid\n10. Charlie", 7, "9. Echo\n\n10. 2. Kid\n10. Charlie", 13],
  ["> - Echo\n>\n>   - \n> - Charlie", 8, "> - Echo\n>\n> - - \n> - Charlie", 15],
  [
    "- [ ] Alpha\n- [x] Echo\n\n  2. Kid\n- [ ] Charlie",
    22,
    "- [ ] Alpha\n- [x] Echo\n\n- [ ] \n\n  2. Kid\n- [ ] Charlie",
    30,
  ],
  [
    "> - [ ] Zed\n>\n>   - \n> - [ ] Charlie",
    11,
    "> - [ ] Zed\n>\n> - [ ] \n>\n>   - \n> - [ ] Charlie",
    22,
  ],
  [
    "> - [ ] Alpha\n> - [x] Bravo\n> - [ ] Charlie\n>\n>   9. Width",
    43,
    "> - [ ] Alpha\n> - [x] Bravo\n> - [ ] Charlie\n>\n> - [ ] \n>\n>   9. Width",
    54,
  ],
] as const) {
  test(`the newline key keeps the blank lines before a sublist that cannot interrupt a paragraph above the new marker line: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
  });
}
