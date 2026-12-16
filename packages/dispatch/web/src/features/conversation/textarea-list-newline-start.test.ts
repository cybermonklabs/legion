/**
 * The newline key at the start of an item's words, or before them on its line, where it puts a
 * new empty item above the item: the split item's own line under that item, an existing empty task
 * it lifts, and a task's box that words follow or that opens a link.
 */

import { expect, test } from "bun:test";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { itemRuns, pressNewline, typeZed } from "./textarea-list-fixture";

// At the start of the item's words, the split item's own line keeps its bytes, its tabs among
// them, but for a number that counts on, and the new empty item's line above it is its indent as
// spaces, its marker, one space, and for a task an unchecked box and one space; so is the line
// above a kept task box, before later content or before the item's words on the next line. A
// padding the number's new digit would take past four columns, where CommonMark reads the words
// as indented code, is written anew as one space, as the editor writes it.
for (const [before, caret, after, placed] of [
  ["1.\tAlpha", 0, "1. \n2.\tAlpha", 7],
  ["9.\tAlpha", 0, "9. \n10.\tAlpha", 8],
  ["-\t[ ] b\n\n\t    code", 0, "- [ ] \n-\t[ ] b\n\n\t    code", 13],
  ["- z\n\t- [ ]\n\t  more", 4, "- z\n    - [ ] \n\t- [ ]\n\t  more", 25],
  ["- z\n\t- [x]\n\n\t  more", 4, "- z\n    - [ ] \n\t- [x] \n\n\t  more", 22],
  ["9. \ta b", 0, "9. \n10. a b", 8],
  ["9. \ta b", 3, "9. \n10. a b", 8],
  ["9. \ta b", 4, "9. \n10. a b", 8],
  ["9) \ta b", 4, "9) \n10) a b", 8],
  ["8. \ta b", 4, "8. \n9. \ta b", 8],
] as const) {
  test(`the newline key keeps the split item's own line under the new empty item: ${JSON.stringify(before)} at ${caret}`, () => {
    expect(pressNewline(before, caret)).toEqual({ caret: placed, text: after });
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
