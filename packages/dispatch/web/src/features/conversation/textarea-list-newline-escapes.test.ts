/**
 * The block syntax the newline key escapes so that words stay words: at the start of the new
 * item's words, in the line it leaves, in a table's delimiter or header row the split would make,
 * and the backslash it keeps at a paragraph's end.
 */

import { expect, test } from "bun:test";

import {
  blockWords,
  gfmItems,
  paragraphWords,
  tablesTree,
} from "../../__tests__/markdown-list-items";
import {
  expectSplitWords,
  expectWordsKept,
  itemRuns,
  plainItems,
  pressNewline,
  typeZed,
} from "./textarea-list-fixture";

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
  walk(tablesTree(markdown));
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
// first line of the new item's content, where a task's box stays as written: GFM reads a task on
// the marker line alone. The caret ends before the backslash, so the words typed there go before
// the words it escapes. Where that later line stands four or more columns past the new item's
// content column, GFM would read it as code, so it goes at that column, spaces or tabs alike:
// CommonMark drops a paragraph line's leading spaces and tabs, so its indent was no word of the
// item before the key, nor is it of the editor's, and the new item's words are the line's own.
// The line the key leaves before the caret stays words too: where what is left of it would read as
// block syntax, judged with the lines before it, as `-` or `==` under a paragraph's line, which
// underlines a heading, `#` there, an empty heading, `***`, a thematic break, or `#`, `-` or `---`
// right after the marker, a backslash escapes its first character, or a number's `.` or `)`; a
// line left that reads as words, as `1.` or `+` under a paragraph's line, which cannot interrupt
// it, stays as it is. A backslash hard break that ends the line the key leaves stays, with `[]()`
// after it, for a caret at the end of that line, which stands after the break, as for one at the
// start of the next line, so the line stays words. GFM reads the editor's items and words after
// the key (`runs`) and after `Zed` typed at the caret (`typed`), and the two items the key leaves,
// their words joined with the whitespace CommonMark drops between them, hold the words GFM read in
// the item before the key (`expectSplitWords`). `|` marks the caret, before the key and after it.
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
  ["- a|[ ] b", "- a\n- |\\[ ] b", plainItems("a", "[ ] b"), plainItems("a", "Zed[ ] b")],
  ["- a|\n  [ ] b", "- a\n- |\n  [ ] b", plainItems("a", "[ ] b"), plainItems("a", "Zed\n[ ] b")],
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
] as const) {
  test(`the newline key leaves no block syntax in the words it splits: ${JSON.stringify(before)}`, () => {
    expectSplitWords(before, after, runs, typed);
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

// A nested item whose line interrupts its parent's words reads the markers that open its own words
// as words, as `2. z` in `- 2. z` right under `y`. A split that moves the parent whole keeps those
// words right above the nested item, so the markers still read as words and keep their bytes. A
// split at the end of the parent's words puts the new marker line, with no words, right above the
// nested item, where they would read as a list, so a backslash keeps them words there.
for (const parent of ["-", "*"]) {
  for (const nested of ["- 2. z", "- 3) z", "* 2. z", "1. 3) z", "- 10. z", "+ 9) z"]) {
    const words = nested.replace(/^\S+ /, "");
    test(`the newline key leaves the markers of a nested item under its parent's words as written: ${JSON.stringify(`${parent} y / ${nested}`)}`, () => {
      const before = `- a\n  ${parent} y\n    ${nested}`;
      const text = `- a\n- \n  ${parent} y\n    ${nested}`;
      expect(pressNewline(before, 3)).toEqual({ caret: 6, text });
      expect(itemRuns(text)).toEqual(plainItems("a", "", "y", words));
      expect(itemRuns(typeZed(text, 6))).toEqual(plainItems("a", "Zed", "y", words));
    });
  }
}

test("the newline key at the end of a parent's words escapes its nested item's markers", () => {
  const text = "- a\n  - y\n  - \n    - 2\\. z";
  expect(pressNewline("- a\n  - y\n    - 2. z", 9)).toEqual({ caret: 14, text });
  expect(itemRuns(text)).toEqual(plainItems("a", "y", "", "2. z"));
});

// Where the parent's words go on past the caret's line, their next line goes between the new
// marker line and the nested item, which still stands under words: its markers read as words with
// a backslash or without one, so they keep their bytes.
for (const [before, caret, after] of [
  ["- a\n  2) y\n     - 2. z", 3, { caret: 6, text: "- a\n- \n  2\\) y\n     - 2. z" }],
  [
    "> - a\n>   2) y\n>      - 2. z",
    5,
    { caret: 10, text: "> - a\n> - \n>   2\\) y\n>      - 2. z" },
  ],
] as const) {
  test(`the newline key leaves a nested item's markers as written under words that go on: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, caret)).toEqual(after);
    expect(itemRuns(after.text)).toEqual(plainItems("a", "2) y", "2. z"));
    expect(itemRuns(after.text.replace("2. z", "2\\. z"))).toEqual(itemRuns(after.text));
  });
}

// A line of markers alone that a split moves into the new item, where it goes on a paragraph that
// moves with it, as `      -` under `a` and `a`, still reads as that paragraph's last line, both
// in GFM's reading and in the box's, so it keeps its bytes; a split before a later chain gives each
// chain after it a blank line. `|` marks the caret, before the key and after it.
for (const [before, after] of [
  [
    "- - a\n  - - \n    - -\n  |a\n  a\n      -\n  - - \n    - -\n  a\n  a\n      -\n  - - \n    - -\n  a\n  a\n      -\n- end",
    "- - a\n  - - \n    - -\n- |a\n  a\n      -\n\n  - - \n    - -\n  a\n  a\n      -\n\n  - - \n    - -\n  a\n  a\n      -\n- end",
  ],
  [
    "- - a\n  - - \n    - -\n  a\n  a\n      -\n  - - \n    - -\n  |a\n  a\n      -\n  - - \n    - -\n  a\n  a\n      -\n- end",
    "- - a\n  - - \n    - -\n  a\n  a\n      -\n\n  - - \n    - -\n- |a\n  a\n      -\n\n  - - \n    - -\n  a\n  a\n      -\n- end",
  ],
] as const) {
  test(`the newline key leaves a moved line of markers alone that goes on a paragraph as written: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
  });
}
