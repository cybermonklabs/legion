/**
 * The newline key on a marker line that holds no words: a task's box alone, an uppercase box
 * alone, a marker before words that open on the next line, where the editor's caret has no place,
 * and an empty sub-item between two, which the key removes.
 */

import { expect, test } from "bun:test";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFootnoteFromMarkdown } from "mdast-util-gfm-footnote";
import { gfmFootnote } from "micromark-extension-gfm-footnote";

import {
  blockWords,
  firstItem,
  type GfmItem,
  gfmItems,
  gfmTree,
  itemWords,
  type MarkdownNode,
  paragraphWords,
} from "../../__tests__/markdown-list-items";
import {
  itemRuns,
  plainRuns,
  pressedNewline,
  pressNewline,
  typeZed,
} from "./textarea-list-fixture";

/** The items GFM reads where the newline key left an unchecked empty task before a task's box in
 *  the sublist under `Zero`: GFM reads each box alone as words until words follow it. The item
 *  that keeps the box holds `words`, and the items `kids` under it. */
function sublistItems(
  words: string,
  checked: boolean | null,
  kids: readonly GfmItem[] = []
): readonly GfmItem[] {
  return [
    ["Zero", null, 1, false],
    ["Alpha", "Zero", 2, false],
    ["[ ]", "Zero", 2, null],
    [words, "Zero", 2, checked],
    ...kids,
    ["Bravo", null, 1, true],
  ];
}

/** The items GFM reads where the newline key left an unchecked empty task before a task's box at
 *  the first level: the item that keeps the box holds `words`. */
function firstLevelItems(words: string, checked: boolean | null): readonly GfmItem[] {
  return [
    ["[ ]", null, 1, null],
    [words, null, 1, checked],
  ];
}

/** `text` with `Zed` typed at the end of the line above the caret's line: the item the newline
 *  key left above a kept task box. */
function typeAbove(text: string, caret: number): string {
  return typeZed(text, text.lastIndexOf("\n", caret - 1));
}

// A task's box alone on such a line is an empty task, as the editor holds it, which has one place,
// where a caret anywhere on the line stands. The editor's Enter there leaves an unchecked empty
// task above and makes a new task of what the item held, which keeps an empty first paragraph and
// gets the caret there. So the line left is `- [ ] `, words typed there make it that task, and the
// new item takes the box and the item's later blocks, a quote, a sublist, fenced code or a heading
// right under the box line, with the caret after the box, where `Zed` typed is the checked task's
// words before them, as in the editor. The server writes that new item with no box, as `- > q`,
// since Markdown cannot write an empty first paragraph before a later block; the box writes the
// empty task as `- [x] `, so that the words typed after the box are the task's. GFM reads the
// editor's items after the key and once `Zed` is typed in either item. `|` marks the caret after
// the key.
for (const [later, laterItems] of [
  ["    > q", []],
  ["    - [ ] kid", [["kid", 3, false]]],
  ["    ```\n    x\n    ```", []],
  ["    # h", []],
] as const) {
  const before = `- [ ] Zero\n  - [ ] Alpha\n  - [x] \n${later}\n- [x] Bravo`;
  const kids = (task: string) =>
    laterItems.map(([words, depth, box]): GfmItem => [words, task, depth, box]);
  for (const at of [25, 28, 29, 30, 33]) {
    test(`the newline key on a task's box alone on its marker line moves the box and the later blocks to the new item: ${JSON.stringify(later)} at ${at}`, () => {
      const after = `- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n  - [x] |\n${later}\n- [x] Bravo`;
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressNewline(before, at)).toEqual({ caret, text });
      expect(gfmItems(text)).toEqual(sublistItems("[x]", null, kids("[x]")));
      expect(gfmItems(typeZed(text, caret))).toEqual(sublistItems("Zed", true, kids("Zed")));
      expect(gfmItems(typeAbove(text, caret))[2]).toEqual(["Zed", "Zero", 2, false]);
    });
  }
}

// Where blank lines and then a paragraph follow the box, they stay as they are, as any later block
// does: wherever the caret stands on the box's line, the line left is an unchecked empty task, as
// the editor leaves it, and the new item keeps the box's line, the blank lines and the paragraph as
// they were written, with the caret after the box. The editor's new task holds that paragraph
// after an empty first one, which Markdown cannot write, and its stored Markdown drops the box and
// the blank lines, as `- more`; the box keeps them, and GFM reads the box alone as words until words
// follow it after a space. A box with no space after it gets one, a tab or spaces after it stay,
// and the caret goes after them, so `Zed` typed there is the task's words, `[ ]` or `[x]`, with the
// paragraph after them in the same item, as the editor holds them, in a sublist, at the first
// level, under a number and in a quote alike. GFM reads the items after the key and once `Zed` is
// typed (`items`): the item that keeps the box holds the words `kept` after the key, and `typed`
// with the box `checked` once `Zed` is typed, and the paragraph after them (`blockWords`); `Zed`
// typed in the item above is an unchecked task. `|` marks the caret after the key.
for (const [before, carets, after, items, [kept, typed, checked]] of [
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [x] \n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32, 33],
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n  - [x] |\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[x]", "Zed", true],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32, 33],
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n  - [ ] |\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[ ]", "Zed", false],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [x]\n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32],
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n  - [x] |\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[x]", "Zed", true],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ]\n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32],
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n  - [ ] |\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[ ]", "Zed", false],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [x]\t\n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32, 33],
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n  - [x]\t|\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[x]", "Zed", true],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [x] \n\n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32, 33],
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n  - [x] |\n\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[x]", "Zed", true],
  ],
  [
    "- [x] \n\n  more",
    [0, 1, 2, 3, 4, 5, 6],
    "- [ ] \n- [x] |\n\n  more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
  [
    "- [x]\n\n  more",
    [0, 1, 2, 3, 4, 5],
    "- [ ] \n- [x] |\n\n  more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
  [
    "-\t[x]\n\n    more",
    [0, 1, 2, 3, 4, 5],
    "- [ ] \n-\t[x] |\n\n    more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
  [
    "-   [x]\n\n    more",
    [0, 1, 2, 3, 4, 5, 6, 7],
    "- [ ] \n-   [x] |\n\n    more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  -\t[x]\n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30],
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n  -\t[x] |\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[x]", "Zed", true],
  ],
  [
    "9.  [x]\n\n    more",
    [0, 1, 2, 3, 4, 5, 6, 7],
    "9. [ ] \n10. [x] |\n\n    more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
  [
    "1. [x] \n\n   more",
    [0, 1, 2, 3, 4, 5, 6, 7],
    "1. [ ] \n2. [x] |\n\n   more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
  [
    "1. [ ]\n\n   more",
    [0, 1, 2, 3, 4, 5, 6],
    "1. [ ] \n2. [ ] |\n\n   more",
    firstLevelItems,
    ["[ ]", "Zed", false],
  ],
  [
    "> - [x] \n>\n>   more",
    [0, 1, 2, 3, 4, 5, 6, 7, 8],
    "> - [ ] \n> - [x] |\n>\n>   more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
  [
    "> - [x]\n>\n>   more",
    [0, 1, 2, 3, 4, 5, 6, 7],
    "> - [ ] \n> - [x] |\n>\n>   more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
] as const) {
  for (const at of carets) {
    test(`the newline key on a task's box alone on its marker line keeps the blank lines and the paragraph after it: ${JSON.stringify(before)} at ${at}`, () => {
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressNewline(before, at)).toEqual({ caret, text });
      expect(gfmItems(text)).toEqual(items(kept, null));
      expect(itemRuns(text)).toEqual(plainRuns(items(kept, null)));
      const zed = typeZed(text, caret);
      expect(gfmItems(zed)).toEqual(items(typed, checked));
      const above = gfmItems(typeAbove(text, caret)).find(([words]) => words === "Zed");
      expect(above?.[3]).toBe(false);
      // An unchecked kept box has the same words as the new item above it. Skip that first item
      // by identity, not by the blocks whose placement this assertion must check.
      for (const [markdown, words] of [
        [text, kept],
        [zed, typed],
      ] as const) {
        const tree = gfmTree(markdown);
        const left = words === "[ ]" ? firstItem(tree, (node) => itemWords(node) === words) : null;
        const item = firstItem(tree, (node) => node !== left && itemWords(node) === words);
        expect(blockWords(item)).toEqual([words, "more"]);
      }
    });
  }
}

// Where such an item's words open on the line after its marker line, the editor's caret has no
// place on the marker line: it enters the item at the start of those words. So the newline key
// anywhere on the marker line, at its start, in its marker, in a task's box or at its end, splits
// the item as at the start of those words: the item keeps its marker line, empty, and the new
// item, the next of its list, takes the words on its own marker line with the caret before them,
// so the words typed there join the first word, as the editor's do. A number counts on, and a
// wider one moves the item's later lines right with it. Where the empty item left opens right after
// a paragraph, which an empty item cannot interrupt, a blank line goes before it, and where it ends
// a line of markers that would read as a thematic break, its list takes the other bullet. A task's
// box alone on the marker line stays there, with the item's lines, and a new unchecked empty task
// goes above them, as above a kept box, with the caret at the start of the words.
// GFM reads the editor's items and words after the key (`items`) and once `Zed` is typed at the
// caret (`typed`). `|` marks the caret after the key.
for (const [before, carets, after, items, typed] of [
  [
    "- Zero\n  - Alpha\n  - \n    more\n    even\n- Bravo",
    [17, 20, 21],
    "- Zero\n  - Alpha\n  - \n  - |more\n    even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["", "Zero", 2, null],
      ["more\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["", "Zero", 2, null],
      ["Zedmore\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  more\n  even\n- Bravo",
    [7, 8, 9],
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
    "1. Zero\n   1. Alpha\n   2. \n      more\n      even\n2. Bravo",
    [20, 24, 26],
    "1. Zero\n   1. Alpha\n   2. \n   3. |more\n      even\n2. Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["", "Zero", 2, null],
      ["more\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["", "Zero", 2, null],
      ["Zedmore\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "9. \n   more\n   even\n10. Bravo",
    [0, 1, 3],
    "9. \n10. |more\n    even\n10. Bravo",
    [
      ["", null, 1, null],
      ["more\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Zedmore\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "> - Zero\n> - \n>   more\n> - Bravo",
    [9, 12, 13],
    "> - Zero\n> - \n> - |more\n> - Bravo",
    [
      ["Zero", null, 1, null],
      ["", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [x] \n    more\n    even\n- [x] Bravo",
    [25, 28, 30, 33, 38],
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n  - [x] \n    |more\n    even\n- [x] Bravo",
    [
      ["Zero", null, 1, false],
      ["Alpha", "Zero", 2, false],
      ["[ ]", "Zero", 2, null],
      ["more\neven", "Zero", 2, true],
      ["Bravo", null, 1, true],
    ],
    [
      ["Zero", null, 1, false],
      ["Alpha", "Zero", 2, false],
      ["[ ]", "Zero", 2, null],
      ["Zedmore\neven", "Zero", 2, true],
      ["Bravo", null, 1, true],
    ],
  ],
  [
    "- [x]\n  words",
    [0, 5, 8],
    "- [ ] \n- [x]\n  |words",
    [
      ["[ ]", null, 1, null],
      ["words", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zedwords", null, 1, true],
    ],
  ],
  [
    "- [ ]\n  words",
    [0, 5],
    "- [ ] \n- [ ]\n  |words",
    [
      ["[ ]", null, 1, null],
      ["words", null, 1, false],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zedwords", null, 1, false],
    ],
  ],
  [
    "Para\n- [ ]\n  words",
    [5, 10, 13],
    "Para\n- [ ] \n- [ ]\n  |words",
    [
      ["[ ]", null, 1, null],
      ["words", null, 1, false],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zedwords", null, 1, false],
    ],
  ],
  [
    "- - - [ ]\n      words",
    [9, 16],
    "- - - [ ] \n    - [ ]\n      |words",
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["[ ]", "", 3, null],
      ["words", "", 3, false],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["[ ]", "", 3, null],
      ["Zedwords", "", 3, false],
    ],
  ],
  [
    "   - [ ]\n\t- -\n      1)\n   b\n      code\n\t1)",
    [0, 8],
    "   - [ ] \n   - [ ]\n\t|- -\n      1)\n   b\n      code\n\t1)",
    [
      ["[ ]", null, 1, null],
      ["- -\n1)\nb\ncode\n1)", null, 1, false],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zed- -\n1)\nb\ncode\n1)", null, 1, false],
    ],
  ],
] as const) {
  for (const at of carets) {
    test(`the newline key on a marker line before the item's words on the next line splits the item at their start: ${JSON.stringify(before)} at ${at}`, () => {
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressNewline(before, at)).toEqual({ caret, text });
      expect(gfmItems(text)).toEqual(items);
      expect(itemRuns(text)).toEqual(plainRuns(items));
      const zed = typeZed(text, caret);
      expect(gfmItems(zed)).toEqual(typed);
      expect(itemRuns(zed)).toEqual(plainRuns(typed));
    });
  }
}

test("the newline key preserves lazy marker words in a moved task's child", () => {
  const before = " # h\n  b\n   - [ ]\n\t-\n        1. -\n        -\t";
  expect(gfmItems(before)).toEqual([
    ["-", null, 1, false],
    ["-", "-", 2, null],
    ["", "-", 2, null],
  ]);
  const { caret, text } = pressedNewline(before, 9);
  const items = [
    ["[ ]", null, 1, null],
    ["-", null, 1, false],
    ["-", "-", 2, null],
    ["", "-", 2, null],
  ] as const;
  expect(caret).toBe(29);
  expect(gfmItems(text)).toEqual(items);
  expect(itemRuns(text)).toEqual(plainRuns(items));
  const typed = [
    ["[ ]", null, 1, null],
    ["Zed-", null, 1, false],
    ["-", "Zed-", 2, null],
    ["", "Zed-", 2, null],
  ] as const;
  const zed = typeZed(text, caret);
  expect(gfmItems(zed)).toEqual(typed);
  expect(itemRuns(zed)).toEqual(plainRuns(typed));
});

// `[X]` asks for no task in the editor: it holds `- [X] ` alone on its marker line as the words
// `[X]`, and its Enter at the end of those words splits the item, the words staying on the first
// item and the paragraph after the blank line going to the new one. GFM reads the editor's items
// after the key, and `Zed` typed at the caret joins the paragraph: the editor's new item holds an
// empty first paragraph before it, which Markdown cannot write, so GFM reads that paragraph as the
// new item's first and `Zed` as more of its words.
for (const at of [5, 6]) {
  test(`the newline key after an uppercase box alone before a blank line and a paragraph splits the words as the editor does: at ${at}`, () => {
    const { caret, text } = pressedNewline("- [X] \n\n  more", at);
    expect(gfmItems(text)).toEqual([
      ["[X]", null, 1, null],
      ["more", null, 1, null],
    ]);
    expect(gfmItems(typeZed(text, caret))).toEqual([
      ["[X]", null, 1, null],
      ["Zed\nmore", null, 1, null],
    ]);
  });
}

// `[X]` is words in the editor wherever it stands, so the newline key after `- [X] ` alone, at the
// end of a list or among other items, makes a new empty item after those words, as the editor's
// Enter does at the end of an item's words: the words `[X]` stay, and `Zed` typed goes into the new
// item. It never ends the list or moves an item out, which would drop the words.
for (const [before, at, items, typed] of [
  [
    "- [X] ",
    6,
    [
      ["[X]", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["[X]", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- Alpha\n- [X] \n- Bravo",
    14,
    [
      ["Alpha", null, 1, null],
      ["[X]", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["[X]", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  - [X] ",
    16,
    [
      ["Alpha", null, 1, null],
      ["[X]", "Alpha", 2, null],
      ["", "Alpha", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["[X]", "Alpha", 2, null],
      ["Zed", "Alpha", 2, null],
    ],
  ],
] as const) {
  test(`the newline key after an uppercase box alone keeps its words and makes a new item, as the editor does: ${JSON.stringify(before)}`, () => {
    const { caret, text } = pressedNewline(before, at);
    expect(gfmItems(text)).toEqual(items);
    expect(gfmItems(typeZed(text, caret))).toEqual(typed);
  });
}

// `[X]` alone on its marker line is the item's words, as the editor holds it, wherever the caret
// stands on that line, and in a sublist too: the newline key before those words, in the marker or
// at their start, splits the item there, the item left empty and the new item taking the words and
// the blank line and the paragraph after them, and inside them it splits the words, as the
// editor's Enter does. After them in a sublist it makes a new empty item of the sublist, where the
// key moved an empty task out. GFM reads the editor's items after the key (`items`), and `Zed`
// typed at the caret joins the words after it (`typed`). `|` marks the caret after the key.
for (const [before, carets, after, items, typed] of [
  [
    "- [X] \n\n  more",
    [0, 1, 2],
    "- \n- |[X] \n\n  more",
    [
      ["", null, 1, null],
      ["[X]", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Zed[X]", null, 1, null],
    ],
  ],
  [
    "- [X] \n\n  more",
    [3],
    "- [\n- |X] \n\n  more",
    [
      ["[", null, 1, null],
      ["X]", null, 1, null],
    ],
    [
      ["[", null, 1, null],
      ["ZedX]", null, 1, null],
    ],
  ],
  [
    "- [X] \n\n  more",
    [4],
    "- [X\n- |] \n\n  more",
    [
      ["[X", null, 1, null],
      ["]", null, 1, null],
    ],
    [
      ["[X", null, 1, null],
      ["Zed]", null, 1, null],
    ],
  ],
  [
    "- [x] One\n  - [X]",
    [17],
    "- [x] One\n  - [X]\n  - |",
    [
      ["One", null, 1, true],
      ["[X]", "One", 2, null],
      ["", "One", 2, null],
    ],
    [
      ["One", null, 1, true],
      ["[X]", "One", 2, null],
      ["Zed", "One", 2, null],
    ],
  ],
] as const) {
  for (const at of carets) {
    test(`the newline key on an uppercase box alone splits its words where the caret stands, as the editor does: ${JSON.stringify(before)} at ${at}`, () => {
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressNewline(before, at)).toEqual({ caret, text });
      expect(gfmItems(text)).toEqual(items);
      expect(gfmItems(typeZed(text, caret))).toEqual(typed);
    });
  }
}

// Before words that open on the next line GFM reads `[X]` alone as a checked task's box, as the
// editor's parser does, so the newline key on its marker line keeps it as for `[x]`: the item keeps
// its lines, under a new unchecked empty task.
test("the newline key on an uppercase box before words on the next line keeps it a task's box", () => {
  expect(pressNewline("- [X]\n  words", 0)).toEqual({ caret: 15, text: "- [ ] \n- [X]\n  words" });
  expect(gfmItems("- [ ] \n- [X]\n  words")).toEqual([
    ["[ ]", null, 1, null],
    ["words", null, 1, true],
  ]);
});

/** A node of the tree CommonMark with footnotes reads, with a list's kind. */
interface ListNode extends MarkdownNode {
  readonly ordered?: boolean | null;
  readonly children?: readonly ListNode[];
}

/** The blocks of `markdown` as CommonMark with footnotes reads them: each list as its kind with
 *  its items' blocks, a footnote's definition or another block as its blocks, a paragraph as its
 *  words. A paragraph of a parent item between its sublists reads otherwise than one of an item in
 *  them. */
function blocks(markdown: string): unknown[] {
  const show = (node: ListNode): unknown[] =>
    (node.children ?? []).map((block) => {
      if (block.type === "paragraph") return paragraphWords(block);
      if (block.type !== "list") return { [block.type]: show(block) };
      return { [block.ordered ? "numbered" : "bullets"]: (block.children ?? []).map(show) };
    });
  return show(
    fromMarkdown(markdown, {
      extensions: [gfmFootnote()],
      mdastExtensions: [gfmFootnoteFromMarkdown()],
    })
  );
}

// An empty sub-item between two sub-items loses its marker, and its line, between blank lines,
// becomes a paragraph line of the parent item at the parent's content column, wherever the caret
// stands on it: the two sublists read as one after the key, and the words typed there are a
// paragraph of the parent between them, as the editor holds them. On a footnote's definition the
// parent's own line holds the label, which takes more columns than the four the definition takes on
// each later line, so that column is the definition's four and the parent's content past them, not
// the sub-item's. `|` marks the caret after the key; `items` holds the parent's blocks after the key
// and once `Zed` is typed, inside the definition where `defined`.
for (const [before, carets, after, kind, defined] of [
  ["- p\n  - q\n  - \n  - y", [10, 12, 14], "- p\n  - q\n\n  |\n\n  - y", "bullets", false],
  [
    "[^9]: - p\n      - q\n      - \n      - y",
    [20, 22, 24, 26, 28],
    "[^9]: - p\n      - q\n\n      |\n\n      - y",
    "bullets",
    true,
  ],
  [
    "[^9]: - p\n\n      - q\n      - \n      - y",
    [25, 29],
    "[^9]: - p\n\n      - q\n\n      |\n\n      - y",
    "bullets",
    true,
  ],
  [
    "[^9]: 1. p\n       - q\n       - \n       - y",
    [22, 26, 31],
    "[^9]: 1. p\n       - q\n\n       |\n\n       - y",
    "numbered",
    true,
  ],
] as const) {
  for (const at of carets) {
    test(`the newline key removes an empty sub-item between two at its parent's content column: ${JSON.stringify(before)} at ${at}`, () => {
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressNewline(before, at)).toEqual({ caret, text });
      const parent = (held: readonly unknown[]) => {
        const list = [{ [kind]: [held] }];
        return defined ? [{ footnoteDefinition: list }] : list;
      };
      const q = { bullets: [["q"]] };
      expect(blocks(text)).toEqual(parent(["p", { bullets: [["q"], ["y"]] }]));
      expect(blocks(typeZed(text, caret))).toEqual(parent(["p", q, "Zed", { bullets: [["y"]] }]));
    });
  }
}
