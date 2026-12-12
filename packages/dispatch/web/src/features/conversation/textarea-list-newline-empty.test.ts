/**
 * The newline key on an empty item: at the first level it ends the list, the later items and the
 * blocks after it kept out, on the last item of a sublist it moves the item out, with the parent's
 * later blocks and their code, in the middle of a sublist it leaves a paragraph of the parent, and
 * on a blank marker line of an item that holds more it splits the item, at the start of its words
 * where they open on the next line.
 */

import { expect, test } from "bun:test";

import {
  blockWords,
  firstItem,
  type GfmItem,
  gfmItems,
  gfmTree,
  itemWords,
  type MarkdownNode,
} from "../../__tests__/markdown-list-items";
import {
  itemRuns,
  listBlocks,
  pressedNewline,
  pressNewline,
  type Run,
  typeZed,
} from "./textarea-list-fixture";

/** The blocks GFM reads in the first list item of `markdown`, in order: each paragraph as its
 *  words, a task's box not among them, and each other block as its type. */
function firstItemBlocks(markdown: string): readonly string[] {
  return blockWords(firstItem(gfmTree(markdown)));
}

/** The runs `itemRuns` reads in the items GFM reads as `items` (`gfmItems`), each item's box and
 *  its words as one run with no mark, none where it holds no words. */
function plainRuns(
  items: readonly GfmItem[]
): readonly (readonly [boolean | null, readonly Run[]])[] {
  return items.map(([words, , , checked]) => [checked, words === "" ? [] : [[words, ""]]]);
}

// On an empty item of the first level, one that holds nothing beyond its marker line, the newline
// key ends the list wherever the caret stands on the line, as the editor's Enter does: the item's
// marker goes, a task's box with it, and a blank line goes between the emptied line and each line
// with words right before and after it, none at the start or the end of the text, so that the
// words typed there are a paragraph of their own outside the list. A quote stays around the line
// and its blank lines. The caret stays on the emptied line. GFM reads the same items after the
// key and after typing `Zed` there: `Zed` is no item.
for (const [before, at, after, caret, items] of [
  ["- ", 2, "", 0, []],
  ["1. ", 3, "", 0, []],
  ["- [x] ", 6, "", 0, []],
  ["- One\n- ", 8, "- One\n\n", 7, [["One", null, 1, null]]],
  ["1. One\n2. ", 10, "1. One\n\n", 8, [["One", null, 1, null]]],
  ["- [ ] One\n- [ ] ", 16, "- [ ] One\n\n", 11, [["One", null, 1, false]]],
  ["> - One\n> - ", 12, "> - One\n>\n> ", 12, [["One", null, 1, null]]],
  ["- Alpha\n- ", 8, "- Alpha\n\n", 9, [["Alpha", null, 1, null]]],
  [
    "- Alpha\n- \n- Bravo",
    10,
    "- Alpha\n\n\n\n- Bravo",
    9,
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  ["- \n- Alpha", 1, "\n\n- Alpha", 0, [["Alpha", null, 1, null]]],
  ["> - Alpha\n> - ", 14, "> - Alpha\n>\n> ", 14, [["Alpha", null, 1, null]]],
  ["- One\n- \nAfter", 8, "- One\n\n\n\nAfter", 7, [["One", null, 1, null]]],
] as const) {
  test(`the newline key on an empty item of the first level ends the list: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(items);
  });
}

/** The blocks GFM reads outside the lists of `markdown`, inside its quote where it opens with one:
 *  each paragraph as its words and each other block as its type. */
function outerBlocks(markdown: string): readonly string[] {
  const tree = gfmTree(markdown);
  const first = tree.children?.[0];
  return blockWords(first?.type === "blockquote" ? first : tree);
}

// Where that empty item ends its list and a blank line follows it, CommonMark reads the blocks
// after it outside the list: an item that opens with a blank line holds none of what follows the
// next blank line. Once the item's marker goes, a block at or past the content column of the item
// before would go on with that item, so the newline key moves each such block to the list's own
// column, as the editor writes it there, wherever the caret stands on the line, after an item with
// a sublist and in a quote too. A list it moves there closes that item, so a block after that list
// stays where it stood unless it starts at the content column of the list's last item, where it
// now stands, or further right: `para` stays three columns in, after `+    l`. GFM reads the
// editor's items and the blocks outside the list after the key (`items`, `blocks`), and `Zed`
// typed at the caret is a paragraph of its own before them (`typed`). `|` marks the caret after
// the key.
for (const [before, carets, after, items, blocks, typed] of [
  [
    "- Zero\n- \n\n  more\n- Bravo",
    [7, 8, 9],
    "- Zero\n\n|\n\nmore\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["list", "more", "list"],
    ["list", "Zed", "more", "list"],
  ],
  [
    "- Zero\n  - Kid\n- \n\n  more\n- Bravo",
    [15, 16, 17],
    "- Zero\n  - Kid\n\n|\n\nmore\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Kid", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
    ["list", "more", "list"],
    ["list", "Zed", "more", "list"],
  ],
  [
    "> - Zero\n> - \n>\n>   more\n> - Bravo",
    [13],
    "> - Zero\n>\n> |\n>\n> more\n> - Bravo",
    [
      ["Zero", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["list", "more", "list"],
    ["list", "Zed", "more", "list"],
  ],
  [
    "- a\n-\n\n  +    l\n\n   para",
    [4, 5],
    "- a\n\n|\n\n+    l\n\n   para",
    [
      ["a", null, 1, null],
      ["l", null, 1, null],
    ],
    ["list", "list", "para"],
    ["list", "Zed", "list", "para"],
  ],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty item that ends a list keeps the blocks after it out of the list: ${JSON.stringify(before)} at ${at}`, () => {
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressNewline(before, at)).toEqual({ caret, text });
      expect(gfmItems(text)).toEqual(items);
      expect(itemRuns(text)).toEqual(plainRuns(items));
      expect(outerBlocks(text)).toEqual(blocks);
      const zed = typeZed(text, caret);
      expect(gfmItems(zed)).toEqual(items);
      expect(outerBlocks(zed)).toEqual(typed);
    });
  }
}

// Where a later item of the list comes after an empty item of the first level and a blank line,
// written at or past the content column of the item before the empty item, GFM reads it as an item
// of the list too, and a paragraph after the list written as far in as a block after the list: the
// empty item holds nothing, and the blank line after its marker line ends it. Once the item's
// marker goes, they would go on with the item before it, so the newline key moves that later item,
// with its lines, and a block after the list it would then take in, to the list's own column, as
// Tab and Shift+Tab keep such lines out, with the caret at the start or the end of the empty item's
// line, in a bullet and a numbered list and in a quote. The editor stores the first row as `*
// Alpha\n\n\n\n* Bravo\n\nPara`. GFM reads the editor's items and the blocks outside the list after
// the key (`items`, `blocks`), and `Zed` typed at the caret is a paragraph of its own between the
// items (`typed`). `|` marks the caret after the key.
for (const [before, carets, after, items, blocks, typed] of [
  [
    "- Alpha\n-\n\n  - Bravo\n\n  Para",
    [8, 9],
    "- Alpha\n\n|\n\n- Bravo\n\nPara",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["list", "Para"],
    ["list", "Zed", "list", "Para"],
  ],
  [
    "- Alpha\n-\n\n   - Bravo\n\n   Para",
    [8, 9],
    "- Alpha\n\n|\n\n- Bravo\n\nPara",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["list", "Para"],
    ["list", "Zed", "list", "Para"],
  ],
  [
    "1. Alpha\n2.\n\n   3. Bravo\n\n   Para",
    [9, 11],
    "1. Alpha\n\n|\n\n3. Bravo\n\nPara",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["list", "Para"],
    ["list", "Zed", "list", "Para"],
  ],
  [
    "> - Alpha\n> -\n>\n>   - Bravo\n>\n>   Para",
    [10, 12, 13],
    "> - Alpha\n>\n> |\n>\n> - Bravo\n>\n> Para",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["list", "Para"],
    ["list", "Zed", "list", "Para"],
  ],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty item keeps a later item and the blocks after the list where GFM read them: ${JSON.stringify(before)} at ${at}`, () => {
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressNewline(before, at)).toEqual({ caret, text });
      expect(gfmItems(text)).toEqual(items);
      expect(itemRuns(text)).toEqual(plainRuns(items));
      expect(outerBlocks(text)).toEqual(blocks);
      const zed = typeZed(text, caret);
      expect(gfmItems(zed)).toEqual(items);
      expect(outerBlocks(zed)).toEqual(typed);
    });
  }
}

// On an empty last item of a sublist, the newline key moves the item out one level, wherever the
// caret stands on the line, as Shift+Tab moves it and as the editor's Enter does: it becomes the
// next item of its parent's list, with the number Shift+Tab gives it. A bare marker gets the
// space after it that typing into the item needs. An empty task stays a task, with an unchecked
// box, as the editor leaves it, and a box with no space after it gets one, so the words typed
// there are the task's. A new empty item that Tab nested under its parent's words is a list item
// too, though CommonMark reads it as more of those words. The caret ends at the end of the moved
// marker line, so the words typed next go into the moved item.
for (const [before, at, after, caret, items, typed] of [
  [
    "- Parent\n  - ",
    13,
    "- Parent\n- ",
    11,
    [
      ["Parent", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["Parent", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- Parent\n  - ",
    9,
    "- Parent\n- ",
    11,
    [
      ["Parent", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["Parent", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "1. Parent\n   1. ",
    16,
    "1. Parent\n1. ",
    13,
    [
      ["Parent", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["Parent", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- One\n  - Two\n  - Three\n  - ",
    27,
    "- One\n  - Two\n  - Three\n- ",
    26,
    [
      ["One", null, 1, null],
      ["Two", "One", 2, null],
      ["Three", "One", 2, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Two", "One", 2, null],
      ["Three", "One", 2, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- One\n  - Two\n  - ",
    18,
    "- One\n  - Two\n- ",
    16,
    [
      ["One", null, 1, null],
      ["Two", "One", 2, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Two", "One", 2, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- One\n  - ",
    10,
    "- One\n- ",
    8,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "1. One\n   1. ",
    13,
    "1. One\n1. ",
    10,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- One\n  -",
    9,
    "- One\n- ",
    8,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "> - One\n>   - ",
    14,
    "> - One\n> - ",
    12,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- [x] One\n  - [ ] ",
    18,
    "- [x] One\n- [ ] ",
    16,
    [
      ["One", null, 1, true],
      ["[ ]", null, 1, null],
    ],
    [
      ["One", null, 1, true],
      ["Zed", null, 1, false],
    ],
  ],
  [
    "- [x] One\n  - [x] ",
    18,
    "- [x] One\n- [ ] ",
    16,
    [
      ["One", null, 1, true],
      ["[ ]", null, 1, null],
    ],
    [
      ["One", null, 1, true],
      ["Zed", null, 1, false],
    ],
  ],
  [
    "- Parent\n  - Before\n  - [ ]",
    27,
    "- Parent\n  - Before\n- [ ] ",
    26,
    [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["[ ]", null, 1, null],
    ],
    [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Zed", null, 1, false],
    ],
  ],
] as const) {
  test(`the newline key moves an empty last item of a sublist out: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// Where the parent of that empty last item holds blocks after its sublist, such as a paragraph,
// code or another sublist, an empty item a blank line follows would end there and leave them out
// of the list. Where the empty item is the first of its sublist, the editor's Enter lifts the item
// and puts those blocks in an item of their own right after it, as ProseMirror's lift does, an
// item that copies the parent: of the parent's list, with a task parent's box before a paragraph,
// as the editor holds one: `[ ]` or `[x]` alone, one before words on its line, or `[X]` alone
// before words that open on the next line, which GFM reads as a checked task's box, but not `[X]`
// alone before none, which is the parent's words. So does the newline key, wherever the caret
// stands on the line, and where the empty item's marker follows its parent's on the line too: the
// blocks' first line takes the next marker of the moved item's list, or of the parent's where the
// moved item goes on no list of the parent's kind, and the blank lines between the moved item and
// them go, and those before the moved item where it goes on the parent's list, so no blank line
// separates it from the item before it. GFM reads the editor's items (`items`); `Zed` typed at the
// caret goes into the moved item (`typed`), and the blocks stay an item of their own in Charlie's
// list (`blocks`).
for (const [before, at, after, caret, items, typed, blocks] of [
  [
    "- Alpha\n- Echo\n\n    - \n\n  Para\n- Charlie",
    22,
    "- Alpha\n- Echo\n- \n- Para\n- Charlie",
    17,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["Para"], ["Charlie"]],
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n  Para\n- Charlie",
    16,
    "- Alpha\n- Echo\n- \n- Para\n- Charlie",
    17,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["Para"], ["Charlie"]],
  ],
  [
    "> - Alpha\n> - Echo\n>\n>     - \n>\n>   Para\n> - Charlie",
    29,
    "> - Alpha\n> - Echo\n> - \n> - Para\n> - Charlie",
    23,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["Para"], ["Charlie"]],
  ],
  [
    "1. Alpha\n2. Echo\n\n   1. \n\n   Para\n3. Charlie",
    24,
    "1. Alpha\n2. Echo\n1. \n2. Para\n3. Charlie",
    20,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["Para"], ["Charlie"]],
  ],
  [
    "- [x] Alpha\n- [x] Echo\n\n    - \n\n  Para\n- [x] Charlie",
    30,
    "- [x] Alpha\n- [x] Echo\n- \n- [x] Para\n- [x] Charlie",
    25,
    [
      ["Alpha", null, 1, true],
      ["Echo", null, 1, true],
      ["", null, 1, null],
      ["Para", null, 1, true],
      ["Charlie", null, 1, true],
    ],
    [
      ["Alpha", null, 1, true],
      ["Echo", null, 1, true],
      ["Zed", null, 1, null],
      ["Para", null, 1, true],
      ["Charlie", null, 1, true],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["Para"], ["Charlie"]],
  ],
  [
    "- [ ] Alpha\n- [ ] Echo\n\n    - [ ] \n\n  Para\n- [ ] Charlie",
    34,
    "- [ ] Alpha\n- [ ] Echo\n- [ ] \n- [ ] Para\n- [ ] Charlie",
    29,
    [
      ["Alpha", null, 1, false],
      ["Echo", null, 1, false],
      ["[ ]", null, 1, null],
      ["Para", null, 1, false],
      ["Charlie", null, 1, false],
    ],
    [
      ["Alpha", null, 1, false],
      ["Echo", null, 1, false],
      ["Zed", null, 1, false],
      ["Para", null, 1, false],
      ["Charlie", null, 1, false],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["Para"], ["Charlie"]],
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n  ```\n  code\n  ```\n- Charlie",
    22,
    "- Alpha\n- Echo\n- \n- ```\n  code\n  ```\n- Charlie",
    17,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["code"], ["Charlie"]],
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n  ---\n- Charlie",
    22,
    "- Alpha\n- Echo\n- \n- ___\n- Charlie",
    17,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["thematicBreak"], ["Charlie"]],
  ],
  [
    "* Alpha\n* Echo\n\n    * \n\n  ***\n* Charlie",
    22,
    "* Alpha\n* Echo\n* \n* ___\n* Charlie",
    17,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["thematicBreak"], ["Charlie"]],
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n  1. Other\n- Charlie",
    22,
    "- Alpha\n- Echo\n- \n- 1. Other\n- Charlie",
    17,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["", null, 1, null],
      ["Other", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Other", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["list"], ["Charlie"]],
  ],
  [
    "- Alpha\n  - Echo\n\n      - \n\n    Para\n  - Charlie\n- Delta",
    26,
    "- Alpha\n  - Echo\n  - \n  - Para\n  - Charlie\n- Delta",
    21,
    [
      ["Alpha", null, 1, null],
      ["Echo", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["Para", "Alpha", 2, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", "Alpha", 2, null],
      ["Zed", "Alpha", 2, null],
      ["Para", "Alpha", 2, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
    [["Echo"], ["Zed"], ["Para"], ["Charlie"]],
  ],
  [
    "1. Alpha\n2. Echo\n\n   - \n\n   Para\n3. Charlie",
    23,
    "1. Alpha\n2. Echo\n\n- \n3. Para\n3. Charlie",
    20,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Para"], ["Charlie"]],
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n  Para\n\n  More\n- Charlie",
    22,
    "- Alpha\n- Echo\n- \n- Para\n\n  More\n- Charlie",
    17,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["Para", "More"], ["Charlie"]],
  ],
  [
    "- [x]Alpha\n- [x]Echo\n\n    - \n\n  Para\n- Charlie",
    28,
    "- [x]Alpha\n- [x]Echo\n- \n- Para\n- Charlie",
    23,
    [
      ["[x]Alpha", null, 1, null],
      ["[x]Echo", null, 1, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["[x]Alpha", null, 1, null],
      ["[x]Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["[x]Alpha"], ["[x]Echo"], ["Zed"], ["Para"], ["Charlie"]],
  ],
  [
    "- Alpha\n- - \n\n  Para\n- Charlie",
    12,
    "- Alpha\n-\n- \n- Para\n- Charlie",
    12,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Zed", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], [], ["Zed"], ["Para"], ["Charlie"]],
  ],
  [
    "- Alpha\n- Echo\n\n    1. \n\n  Para\n- Charlie",
    23,
    "- Alpha\n- Echo\n\n1. \n- Para\n- Charlie",
    19,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Para"], ["Charlie"]],
  ],
  [
    "- Alpha\n- [X]\n  Echo\n\n    - \n\n  Para\n- Charlie",
    28,
    "- Alpha\n- [X]\n  Echo\n- \n- [X] Para\n- Charlie",
    23,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, true],
      ["", null, 1, null],
      ["Para", null, 1, true],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, true],
      ["Zed", null, 1, null],
      ["Para", null, 1, true],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["Para"], ["Charlie"]],
  ],
  [
    "- Alpha\n- [x]\n  Echo\n\n    - \n\n  Para\n- Charlie",
    28,
    "- Alpha\n- [x]\n  Echo\n- \n- [x] Para\n- Charlie",
    23,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, true],
      ["", null, 1, null],
      ["Para", null, 1, true],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, true],
      ["Zed", null, 1, null],
      ["Para", null, 1, true],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo"], ["Zed"], ["Para"], ["Charlie"]],
  ],
  [
    "- Alpha\n- [X]\n\n    - \n\n  Para\n- Charlie",
    21,
    "- Alpha\n- [X]\n- \n- Para\n- Charlie",
    16,
    [
      ["Alpha", null, 1, null],
      ["[X]", null, 1, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["[X]", null, 1, null],
      ["Zed", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["[X]"], ["Zed"], ["Para"], ["Charlie"]],
  ],
] as const) {
  test(`the newline key on an empty last item puts its parent's later blocks in an item of their own: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    const zed = typeZed(after, caret);
    expect(gfmItems(zed)).toEqual(typed);
    expect(listBlocks(zed, "Charlie")).toEqual(blocks);
  });
}

// The editor keeps the code of those blocks as it was. Where the first of them is indented code,
// the newline key keeps its blanks past the parent's content column after the new marker, and its
// later lines where they were, so it stays code. Any other block but a paragraph, a fence or a
// quote, whose first line stands past that column moves left by as much, its later lines as far
// as that column, so the new marker keeps its own padding, a fence's code keeps its own, and a
// block after it at that column stays in the new item (`blocks`), also once `Zed` is typed.
for (const [before, after, blocks, code] of [
  [
    "- Alpha\n- Echo\n\n    - \n\n      code\n- Charlie",
    "- Alpha\n- Echo\n- \n-     code\n- Charlie",
    ["code"],
    "code",
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n   ```\n    code\n   ```\n- Charlie",
    "- Alpha\n- Echo\n- \n- ```\n   code\n  ```\n- Charlie",
    ["code"],
    " code",
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n    ```\n      code\n    ```\n\n  After\n- Charlie",
    "- Alpha\n- Echo\n- \n- ```\n    code\n  ```\n\n  After\n- Charlie",
    ["code", "After"],
    "  code",
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n   > Quote\n   > more\n\n  After\n- Charlie",
    "- Alpha\n- Echo\n- \n- > Quote\n  > more\n\n  After\n- Charlie",
    ["blockquote", "After"],
    undefined,
  ],
] as const) {
  test(`the newline key keeps the blocks it puts in an item of their own as they were: ${JSON.stringify(before)}`, () => {
    const codeOf = (node: MarkdownNode): string | undefined =>
      node.type === "code"
        ? node.value
        : node.children?.map(codeOf).find((value) => value !== undefined);
    expect(codeOf(gfmTree(before))).toBe(code);
    expect(pressNewline(before, 22)).toEqual({ caret: 17, text: after });
    expect(gfmItems(after)).toEqual([
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ]);
    expect(listBlocks(after, "Charlie")).toEqual([["Alpha"], ["Echo"], [], blocks, ["Charlie"]]);
    expect(codeOf(gfmTree(after))).toBe(code);
    const zed = typeZed(after, 17);
    expect(gfmItems(zed)).toEqual([
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ]);
    expect(listBlocks(zed, "Charlie")).toEqual([["Alpha"], ["Echo"], ["Zed"], blocks, ["Charlie"]]);
    expect(codeOf(gfmTree(zed))).toBe(code);
  });
}

/** The items GFM reads after the newline key on the empty last item of the sublist under Zero,
 *  after Alpha, where Zero holds blocks after that sublist, with `moved` the moved item's words:
 *  Zero, Alpha, the moved item, and the new item, which holds an empty item and then Zero's later
 *  blocks, before Bravo. */
function movedItems(moved: string) {
  return [
    ["Zero", null, 1, null],
    ["Alpha", "Zero", 2, null],
    [moved, null, 1, null],
    ["", null, 1, null],
    ["", "", 2, null],
    ["Bravo", null, 1, null],
  ] as const;
}

// Where the empty item comes after other items of its sublist, the item the editor's Enter puts
// the parent's later blocks in holds an empty item of that sublist first: ProseMirror's
// `splitListItem` copies the parent and the sublist around the moved item, and the sublist keeps
// an empty item. That new item's first paragraph is empty, which Markdown cannot write before a
// later block, so the newline key writes it as the server stores it: the new marker and the
// sublist's first marker on a line of their own, as in `- - ` and `3. 1. `, in place of the blank
// lines, and the blocks on the lines after it, each as far from the new item's content column as
// it stood from the parent's, or at that column where the empty inner item would take it in. So
// it does with a blank line before the blocks or none, before a paragraph or a list, in a quote,
// under a task, where the new item gets no box, and in a sublist deeper down. Indented code there
// is in the rows below. The caret ends in the moved item. GFM reads the
// editor's items after the key (`items`) and once `Zed` is typed at the caret (`typed`), and the
// moved item's list holds the new item with the empty item and the blocks (`blocks`). `|` marks
// the caret after the key.
for (const [before, carets, after, items, typed, blocks] of [
  [
    "- Zero\n  - Alpha\n  - \n\n    more\n- Bravo",
    [17, 20, 21],
    "- Zero\n  - Alpha\n- |\n- - \n  more\n- Bravo",
    movedItems(""),
    movedItems("Zed"),
    [["Zero", "list"], ["Zed"], ["list", "more"], ["Bravo"]],
  ],
  [
    "* Zero\n  * Alpha\n  * \n\n    more\n* Bravo",
    [21],
    "* Zero\n  * Alpha\n* |\n* * \n  more\n* Bravo",
    movedItems(""),
    movedItems("Zed"),
    [["Zero", "list"], ["Zed"], ["list", "more"], ["Bravo"]],
  ],
  [
    "+ Zero\n  + Alpha\n  + \n\n    more\n+ Bravo",
    [21],
    "+ Zero\n  + Alpha\n+ |\n+ + \n  more\n+ Bravo",
    movedItems(""),
    movedItems("Zed"),
    [["Zero", "list"], ["Zed"], ["list", "more"], ["Bravo"]],
  ],
  [
    "1. Zero\n   1. Alpha\n   2. \n\n      more\n2. Bravo",
    [20, 24, 26],
    "1. Zero\n   1. Alpha\n2. |\n3. 1. \n   more\n2. Bravo",
    movedItems(""),
    movedItems("Zed"),
    [["Zero", "list"], ["Zed"], ["list", "more"], ["Bravo"]],
  ],
  [
    "1) Zero\n   1) Alpha\n   2) \n\n      more\n2) Bravo",
    [26],
    "1) Zero\n   1) Alpha\n2) |\n3) 1) \n   more\n2) Bravo",
    movedItems(""),
    movedItems("Zed"),
    [["Zero", "list"], ["Zed"], ["list", "more"], ["Bravo"]],
  ],
  [
    "- Zero\n  - Alpha\n  - \n  more\n- Bravo",
    [21],
    "- Zero\n  - Alpha\n- |\n- - \n  more\n- Bravo",
    movedItems(""),
    movedItems("Zed"),
    [["Zero", "list"], ["Zed"], ["list", "more"], ["Bravo"]],
  ],
  [
    "- Zero\n  - Alpha\n  - \n\n  1. one\n- Bravo",
    [21],
    "- Zero\n  - Alpha\n- |\n- - \n  1. one\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["one", "", 2, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["one", "", 2, null],
      ["Bravo", null, 1, null],
    ],
    [["Zero", "list"], ["Zed"], ["list", "list"], ["Bravo"]],
  ],
  [
    "> - Zero\n>   - Alpha\n>   - \n>\n>     more\n> - Bravo",
    [27],
    "> - Zero\n>   - Alpha\n> - |\n> - - \n>   more\n> - Bravo",
    movedItems(""),
    movedItems("Zed"),
    [["Zero", "list"], ["Zed"], ["list", "more"], ["Bravo"]],
  ],
  [
    "- [x] Zero\n  - [ ] Alpha\n  - [ ] \n\n  more\n- [x] Bravo",
    [33],
    "- [x] Zero\n  - [ ] Alpha\n- [ ] |\n- - \n  more\n- [x] Bravo",
    [
      ["Zero", null, 1, true],
      ["Alpha", "Zero", 2, false],
      ["[ ]", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", null, 1, true],
    ],
    [
      ["Zero", null, 1, true],
      ["Alpha", "Zero", 2, false],
      ["Zed", null, 1, false],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", null, 1, true],
    ],
    [["Zero", "list"], ["Zed"], ["list", "more"], ["Bravo"]],
  ],
  [
    "- Zero\n  - Alpha\n    - Kid\n    - \n\n      more\n- Bravo",
    [33],
    "- Zero\n  - Alpha\n    - Kid\n  - |\n  - - \n    more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["Kid", "Alpha", 3, null],
      ["", "Zero", 2, null],
      ["", "Zero", 2, null],
      ["", "", 3, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["Kid", "Alpha", 3, null],
      ["Zed", "Zero", 2, null],
      ["", "Zero", 2, null],
      ["", "", 3, null],
      ["Bravo", null, 1, null],
    ],
    [["Alpha", "list"], ["Zed"], ["list", "more"]],
  ],
  [
    "- Alpha\n- Echo\n\n    - Kid\n    - \n\n  Para\n- Charlie",
    [32],
    "- Alpha\n- Echo\n\n    - Kid\n- |\n- - \n  Para\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Kid", "Echo", 2, null],
      ["", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Kid", "Echo", 2, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo", "list"], ["Zed"], ["list", "Para"], ["Charlie"]],
  ],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty last item after others puts an empty item before the parent's later blocks: ${JSON.stringify(before)} at ${at}`, () => {
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressNewline(before, at)).toEqual({ caret, text });
      expect(gfmItems(text)).toEqual(items);
      expect(itemRuns(text)).toEqual(plainRuns(items));
      const zed = typeZed(text, caret);
      expect(gfmItems(zed)).toEqual(typed);
      expect(itemRuns(zed)).toEqual(plainRuns(typed));
      expect(listBlocks(zed, "Zed")).toEqual(blocks);
    });
  }
}

// The blocks the empty item the new item opens with would take in, from the first on, which start
// at its content column or further right, go to the new item's content column instead, as a key
// keeps the blocks after a list out of an item it puts right before them: fenced code, by its
// leading spaces only, so GFM reads the same code in the new item, with backticks or tildes and
// under a parent whose content starts four columns in; a list, and a later block that the list's
// last item would then take in, which goes to that column too, so it stays a block of the new item
// after the list, as it was the parent's after its sublist, with `*` or `+` and under a parent whose
// content starts four columns in. GFM reads the editor's items after the key (`items`) and once
// `Zed` is typed at the caret (`typed`), and the moved item's list holds the new item with the
// empty item and the blocks (`blocks`). `|` marks the caret, before the key and after it.
function liftedItems(moved: string, kids: readonly string[] = []): readonly GfmItem[] {
  return [
    ["a", null, 1, null],
    ["b", "a", 2, null],
    [moved, null, 1, null],
    ["", null, 1, null],
    ["", "", 2, null],
    ...kids.map((kid): GfmItem => [kid, "", 2, null]),
  ];
}
for (const [before, after, kids, blocks] of [
  [
    "- a\n  - b\n  - |\n\n    ```\n    x\n    ```",
    "- a\n  - b\n- |\n- - \n  ```\n  x\n  ```",
    [],
    [["a", "list"], ["Zed"], ["list", "code"]],
  ],
  [
    "- a\n  - b\n  - |\n\n    ~~~\n    x\n    ~~~",
    "- a\n  - b\n- |\n- - \n  ~~~\n  x\n  ~~~",
    [],
    [["a", "list"], ["Zed"], ["list", "code"]],
  ],
  [
    "-   a\n    - b\n    - |\n\n      ```\n      x\n      ```",
    "-   a\n    - b\n- |\n- - \n  ```\n  x\n  ```",
    [],
    [["a", "list"], ["Zed"], ["list", "code"]],
  ],
  [
    "- a\n  - b\n  - |\n\n    * c\n\n    d",
    "- a\n  - b\n- |\n- - \n  * c\n\n  d",
    ["c"],
    [["a", "list"], ["Zed"], ["list", "list", "d"]],
  ],
  [
    "- a\n  - b\n  - |\n\n    + y\n\n    d",
    "- a\n  - b\n- |\n- - \n  + y\n\n  d",
    ["y"],
    [["a", "list"], ["Zed"], ["list", "list", "d"]],
  ],
  [
    "-   a\n    - b\n    - |\n\n      * c\n\n      d",
    "-   a\n    - b\n- |\n- - \n  * c\n\n  d",
    ["c"],
    [["a", "list"], ["Zed"], ["list", "list", "d"]],
  ],
] as const) {
  test(`the newline key on an empty last item after others keeps the blocks the empty item would take in out of it: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(liftedItems("", kids));
    const zed = typeZed(text, caret);
    expect(gfmItems(zed)).toEqual(liftedItems("Zed", kids));
    expect(listBlocks(zed, "Zed")).toEqual(blocks);
  });
}

/** The last block of the last item of the last list GFM reads in `markdown`, inside its quote where
 *  it opens with one, as JSON with no positions: the block the rows below move. */
function lastItemBlock(markdown: string): string {
  const top = gfmTree(markdown).children?.at(-1);
  const list = top?.type === "blockquote" ? top.children?.at(-1) : top;
  const block = list?.children?.at(-1)?.children?.at(-1);
  return JSON.stringify(block, (key, value) => (key === "position" ? undefined : value));
}

// Each line of such a block stays where CommonMark read it: a later line written left of the
// block's first line moves less than that line, as far as the parent's content column and no
// further, and an item of a list moves only as far as its own marker can, with its lines. So the
// code and the closing fence of fenced code written left of its opening fence stay in the new
// item, where GFM reads the same code, under a bullet, in a quote and under a number alike; so do
// a later item of a list written left of its first, with a block of its own, and a later line of a
// quote. GFM reads the moved block in the new item as it read it in the parent (`lastItemBlock`),
// the editor's items after the key and once `Zed` is typed at the caret, the list's items `kids`
// among them (`liftedItems`), and the moved item's list holds the new item with the empty item and
// the block (`blocks`). `|` marks the caret, before the key and after it.
for (const [before, after, kids, blocks] of [
  [
    "- a\n  - b\n  - |\n\n    ```\n  x\n    ```",
    "- a\n  - b\n- |\n- - \n  ```\n  x\n  ```",
    [],
    [["a", "list"], ["Zed"], ["list", "code"]],
  ],
  [
    "> - a\n>   - b\n>   - |\n>\n>     ```\n>   x\n>     ```",
    "> - a\n>   - b\n> - |\n> - - \n>   ```\n>   x\n>   ```",
    [],
    [["a", "list"], ["Zed"], ["list", "code"]],
  ],
  [
    "1. a\n   1. b\n   2. |\n\n      ```\n   x\n      ```",
    "1. a\n   1. b\n2. |\n3. 1. \n   ```\n   x\n   ```",
    [],
    [["a", "list"], ["Zed"], ["list", "code"]],
  ],
  [
    "- a\n  - b\n  - |\n\n    * c\n  * d",
    "- a\n  - b\n- |\n- - \n  * c\n  * d",
    ["c", "d"],
    [["a", "list"], ["Zed"], ["list", "list"]],
  ],
  [
    "- a\n  - b\n  - |\n\n    * c\n  * d\n\n    dd",
    "- a\n  - b\n- |\n- - \n  * c\n  * d\n\n    dd",
    ["c", "d"],
    [["a", "list"], ["Zed"], ["list", "list"]],
  ],
  [
    "- a\n  - b\n  - |\n\n    > q\n  > r",
    "- a\n  - b\n- |\n- - \n  > q\n  > r",
    [],
    [["a", "list"], ["Zed"], ["list", "blockquote"]],
  ],
] as const) {
  test(`the newline key keeps each line of a block it moves out of the empty item where CommonMark read it: ${JSON.stringify(before)}`, () => {
    const source = before.replace("|", "");
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(source, before.indexOf("|"))).toEqual({ caret, text });
    expect(lastItemBlock(text)).toBe(lastItemBlock(source));
    expect(gfmItems(text)).toEqual(liftedItems("", kids));
    const zed = typeZed(text, caret);
    expect(lastItemBlock(zed)).toBe(lastItemBlock(source));
    expect(gfmItems(zed)).toEqual(liftedItems("Zed", kids));
    expect(listBlocks(zed, "Zed")).toEqual(blocks);
  });
}

// Where the empty item is its list's only one, the new item opens with that block on its marker
// line, and an item of a list there written left of its first moves only as far as its own marker
// can, so its own block stays in it: GFM reads the list in the new item as it read it in the
// parent.
test("the newline key keeps a later item of a list it puts in an item of its own where CommonMark read it", () => {
  const before = "- a\n\n  - \n\n    * c\n  * d\n\n    dd";
  const text = "- a\n- \n- * c\n  * d\n\n    dd";
  expect(pressNewline(before, 9)).toEqual({ caret: 6, text });
  expect(lastItemBlock(text)).toBe(lastItemBlock(before));
  expect(gfmItems(text)).toEqual([
    ["a", null, 1, null],
    ["", null, 1, null],
    ["", null, 1, null],
    ["c", "", 2, null],
    ["d", "", 2, null],
  ]);
});

// Where no change of a block's leading spaces keeps it reading as it did, the key changes nothing:
// once the fence moves to the new item's content column, a code line two columns past the fence
// that looks like a closing fence would close the code, and four columns past it, where it stays
// code, it would read with two more spaces.
test("the newline key changes nothing where only more than leading spaces would keep fenced code where CommonMark read it", () => {
  const before = "- a\n  - b\n  - \n\n    ```\n      ```\n    ```";
  expect(pressNewline(before, 14)).toEqual({ caret: 14, text: before });
});

// On an empty item whose marker another item's marker comes before on its line, through a quote
// that item opens there, as in `- > - `, the line is that item's marker line, so the newline key
// removes only the empty item's marker, as on the line `- - `: the quote stays in the outer item,
// with a later line of the quote and its items, as the editor leaves the emptied line a paragraph
// of the quote, and adds no item to the outer list. So it does in a numbered list, in quotes
// nested on the line and in a quote's list. The caret ends where the marker was, where `Zed` typed
// is the words of the innermost quote (`quoted`), as in the editor. GFM reads the editor's items
// after the key (`items`). `|` marks the caret, before the key and after it.
function quotedWords(markdown: string): readonly string[] {
  let quote = firstItem(gfmTree(markdown), (item) => item.children?.[0]?.type === "blockquote")
    ?.children?.[0];
  while (quote?.children?.[0]?.type === "blockquote") quote = quote.children[0];
  return blockWords(quote);
}
for (const [before, after, items, quoted] of [
  [
    "- a\n- > -|",
    "- a\n- > |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
    ],
    ["Zed"],
  ],
  [
    "- > -|\n  > - b",
    "- > |\n  > - b",
    [
      ["", null, 1, null],
      ["b", "", 2, null],
    ],
    ["Zed", "list"],
  ],
  [
    "1. a\n2. > -|",
    "1. a\n2. > |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
    ],
    ["Zed"],
  ],
  [
    "- a\n- > > -|",
    "- a\n- > > |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
    ],
    ["Zed"],
  ],
  [
    "> - a\n> - > -|",
    "> - a\n> - > |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
    ],
    ["Zed"],
  ],
] as const) {
  test(`the newline key on an empty item in a quote on another item's marker line removes only its marker: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(items);
    const zed = typeZed(text, caret);
    expect(gfmItems(zed)).toEqual(items);
    expect(quotedWords(zed)).toEqual(quoted);
  });
}

// Where the newline key's change on an empty item would take indented code after the list out of
// the place CommonMark gave it, and no change of its leading spaces keeps it there, the key changes
// nothing: it is taken, and the text and the caret stay, as Tab and Shift+Tab leave them where
// they move nothing. The list's end at the first level would put the code in the item before it,
// at or past whose content column the code stands, and the move of an empty last item out of a
// sublist after other items puts the parent's later blocks right under the empty item the new item
// opens with, which would take code in at any column that keeps it code. The editor's Enter writes
// such code fenced, which is more than a change of leading spaces. So it is in a numbered list, in
// a quote, in a sublist deeper down and with a later item, the caret at the start or the end of
// the empty item's line (`carets`).
for (const [before, carets] of [
  ["- Alpha\n- \n\n      code", [8, 10]],
  ["- Zero\n- \n\n      code\n- Bravo", [9]],
  ["1. Alpha\n2. \n\n       code", [9, 12]],
  ["> - Alpha\n> - \n>\n>       code", [12, 14]],
  ["- P\n  - Alpha\n  - \n\n      code", [16, 18]],
  ["- Zero\n  - Alpha\n  - \n\n      code\n- Bravo", [21]],
  ["- Z\n  - P\n    - Alpha\n    - \n\n        code", [26, 28]],
  ["> - P\n>   - Alpha\n>   - \n>\n>       code", [22, 24]],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty item changes nothing where no leading spaces keep code after the list: ${JSON.stringify(before)} at ${at}`, () => {
      expect(pressNewline(before, at)).toEqual({ caret: at, text: before });
    });
  }
}

// Where the parent's list goes on after the parent, with an item written at or past the content
// column of the item the newline key moves out, CommonMark reads that item as one of the parent's
// list, since the parent's content starts further right still. Once the empty item moves out to the
// parent's marker column, that item would go on with it, or with the item of its own the parent's
// later blocks go in, so the key moves it, with its lines, to the column of the blocks that hold
// the parent's list, as Shift+Tab keeps it there and as the editor's Enter leaves it, in a quote
// too. The editor holds `P`, the empty item and `Q` at the first level for the first row, and
// stores the second as `* P\n\n  * a\n*\n*\n\n  *\n\n  para\n* Q`, whose new item GFM reads
// apart from its empty inner item there, where the box writes them on one line as the server
// does. GFM reads the editor's items after the key (`items`) and once `Zed` is typed at the caret
// (`typed`). `|` marks the caret after the key.
for (const [before, carets, after, items, typed] of [
  [
    "-   P\n    - a\n    -\n  - Q",
    [14, 19],
    "-   P\n    - a\n- |\n- Q",
    [
      ["P", null, 1, null],
      ["a", "P", 2, null],
      ["", null, 1, null],
      ["Q", null, 1, null],
    ],
    [
      ["P", null, 1, null],
      ["a", "P", 2, null],
      ["Zed", null, 1, null],
      ["Q", null, 1, null],
    ],
  ],
  [
    "-   P\n    - a\n    -\n\n    para\n  - Q",
    [14, 19],
    "-   P\n    - a\n- |\n- - \n  para\n- Q",
    [
      ["P", null, 1, null],
      ["a", "P", 2, null],
      ["", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Q", null, 1, null],
    ],
    [
      ["P", null, 1, null],
      ["a", "P", 2, null],
      ["Zed", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Q", null, 1, null],
    ],
  ],
  [
    "> -   P\n>     - a\n>     -\n>   - Q",
    [18, 25],
    "> -   P\n>     - a\n> - |\n> - Q",
    [
      ["P", null, 1, null],
      ["a", "P", 2, null],
      ["", null, 1, null],
      ["Q", null, 1, null],
    ],
    [
      ["P", null, 1, null],
      ["a", "P", 2, null],
      ["Zed", null, 1, null],
      ["Q", null, 1, null],
    ],
  ],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty last item keeps the parent list's later items where GFM read them: ${JSON.stringify(before)} at ${at}`, () => {
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressNewline(before, at)).toEqual({ caret, text });
      expect(gfmItems(text)).toEqual(items);
      expect(gfmItems(typeZed(text, caret))).toEqual(typed);
    });
  }
}

// On an empty item of a sublist with an item after it, the newline key takes the marker away, a
// task's box with it, and leaves the line in the parent item at the parent's content column, as
// the editor's Enter makes the item a paragraph of the parent. A blank line goes between that line
// and the items right before and after it, which stay in sublists of the parent: without it a
// later number other than 1 could not interrupt the paragraph typed there. The later items keep
// their numbers, and the blank lines keep the quote prefix. The caret ends on the line at the
// parent's content column, where `Zed` typed is a paragraph of the parent between its sublists.
for (const [before, at, after, caret, items] of [
  [
    "- Parent\n  - Before\n  - \n  - Tail",
    24,
    "- Parent\n  - Before\n\n  \n\n  - Tail",
    23,
    [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Tail", "Parent", 2, null],
    ],
  ],
  [
    "1. Parent\n   1. Before\n   2. \n   3. Tail",
    29,
    "1. Parent\n   1. Before\n\n   \n\n   3. Tail",
    27,
    [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Tail", "Parent", 2, null],
    ],
  ],
  [
    "- [ ] Parent\n  - [ ] Before\n  - [ ] \n  - [ ] Tail",
    36,
    "- [ ] Parent\n  - [ ] Before\n\n  \n\n  - [ ] Tail",
    31,
    [
      ["Parent", null, 1, false],
      ["Before", "Parent", 2, false],
      ["Tail", "Parent", 2, false],
    ],
  ],
  [
    "> - Parent\n>   - Before\n>   - \n>   - Tail",
    30,
    "> - Parent\n>   - Before\n>\n>   \n>\n>   - Tail",
    30,
    [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Tail", "Parent", 2, null],
    ],
  ],
] as const) {
  test(`the newline key on an empty item inside a sublist with an item after it leaves a paragraph line of the parent: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    const typed = typeZed(after, caret);
    expect(gfmItems(typed)).toEqual(items);
    expect(firstItemBlocks(typed)).toEqual(["Parent", "list", "Zed", "list"]);
  });
}

// Where a later item of that sublist comes after the empty item and a blank line, written at or
// past the content column of the item before the empty item, GFM reads it as an item of the
// sublist, and a paragraph of the parent after it written as far in as the parent's: the empty item
// holds nothing, and the blank line after its marker line ends it. Once the marker goes, they
// would go on with the item before it, so the newline key moves that later item, with its lines,
// and a paragraph it would then take in, to the parent's content column, as at the first level,
// with the caret at the start of the line, at the marker or at the end of the line, in a bullet
// and a numbered sublist, one deeper down and a quote, and where the parent's marker follows
// another on its line, as in `- - P`. The editor stores the first row as `* P\n\n
//   * Alpha\n\n\n\n  * Bravo\n\n  Para`. GFM reads the editor's items after the key and once `Zed`
// is typed at the caret (`items`), with Para a paragraph of P, and `Zed` one between P's sublists.
// In a quote the editor holds the same items and blocks, but its stored Markdown drops the blank
// line between Bravo's list and Para, where GFM then reads Para as more of Bravo's words. `|` marks
// the caret after the key.
for (const [before, carets, after, items] of [
  [
    "- P\n  - Alpha\n  -\n\n    - Bravo\n\n    Para",
    [14, 16, 17],
    "- P\n  - Alpha\n\n  |\n\n  - Bravo\n\n  Para",
    [
      ["P", null, 1, null],
      ["Alpha", "P", 2, null],
      ["Bravo", "P", 2, null],
    ],
  ],
  [
    "- P\n  - Alpha\n  -\n\n     - Bravo\n\n     Para",
    [17],
    "- P\n  - Alpha\n\n  |\n\n  - Bravo\n\n  Para",
    [
      ["P", null, 1, null],
      ["Alpha", "P", 2, null],
      ["Bravo", "P", 2, null],
    ],
  ],
  [
    "1. P\n   1. Alpha\n   2.\n\n      3. Bravo\n\n      Para",
    [17, 22],
    "1. P\n   1. Alpha\n\n   |\n\n   3. Bravo\n\n   Para",
    [
      ["P", null, 1, null],
      ["Alpha", "P", 2, null],
      ["Bravo", "P", 2, null],
    ],
  ],
  [
    "- Z\n  - P\n    - Alpha\n    -\n\n      - Bravo\n\n      Para",
    [27],
    "- Z\n  - P\n    - Alpha\n\n    |\n\n    - Bravo\n\n    Para",
    [
      ["Z", null, 1, null],
      ["P", "Z", 2, null],
      ["Alpha", "P", 3, null],
      ["Bravo", "P", 3, null],
    ],
  ],
  [
    "> - P\n>   - Alpha\n>   -\n>\n>     - Bravo\n>\n>     Para",
    [18, 23],
    "> - P\n>   - Alpha\n>\n>   |\n>\n>   - Bravo\n>\n>   Para",
    [
      ["P", null, 1, null],
      ["Alpha", "P", 2, null],
      ["Bravo", "P", 2, null],
    ],
  ],
  [
    "- - P\n    - Alpha\n    -\n\n      - Bravo\n\n      Para",
    [18, 23],
    "- - P\n    - Alpha\n\n    |\n\n    - Bravo\n\n    Para",
    [
      ["", null, 1, null],
      ["P", "", 2, null],
      ["Alpha", "P", 3, null],
      ["Bravo", "P", 3, null],
    ],
  ],
  [
    "1. 1. P\n      1. Alpha\n      2.\n\n         3. Bravo\n\n         Para",
    [23, 31],
    "1. 1. P\n      1. Alpha\n\n      |\n\n      3. Bravo\n\n      Para",
    [
      ["", null, 1, null],
      ["P", "", 2, null],
      ["Alpha", "P", 3, null],
      ["Bravo", "P", 3, null],
    ],
  ],
  [
    "> - - P\n>     - Alpha\n>     -\n>\n>       - Bravo\n>\n>       Para",
    [22, 29],
    "> - - P\n>     - Alpha\n>\n>     |\n>\n>     - Bravo\n>\n>     Para",
    [
      ["", null, 1, null],
      ["P", "", 2, null],
      ["Alpha", "P", 3, null],
      ["Bravo", "P", 3, null],
    ],
  ],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty item inside a sublist keeps a later item and the parent's later blocks where GFM read them: ${JSON.stringify(before)} at ${at}`, () => {
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressNewline(before, at)).toEqual({ caret, text });
      expect(gfmItems(text)).toEqual(items);
      expect(listBlocks(text, "P")).toEqual([["P", "list", "Para"]]);
      const zed = typeZed(text, caret);
      expect(gfmItems(zed)).toEqual(items);
      expect(listBlocks(zed, "P")).toEqual([["P", "list", "Zed", "list", "Para"]]);
    });
  }
}

// An item is empty only when it holds nothing beyond its marker line. On a blank marker line
// whose item holds more, but no words on the next line (below), nothing after the marker but
// maybe a task's box, the newline key splits the item as the editor's Enter does: the line keeps
// an empty item, and the new item of the same list takes everything the item held. The caret ends
// at the end of the new item's marker line.
for (const [before, after, caret, items] of [
  [
    "- \n  - B",
    "- \n- \n  - B",
    5,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "-\n  - B",
    "-\n- \n  - B",
    4,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "1. \n   1. B",
    "1. \n2. \n   1. B",
    7,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "> - \n>   - B",
    "> - \n> - \n>   - B",
    9,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
] as const) {
  test(`the newline key on a blank marker line of an item that holds more splits it: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

/** The items GFM reads where the newline key left a plain empty item before a task's box in the
 *  sublist under `Zero`: the item that keeps the box holds `words`, and the items `kids` under
 *  it. */
function sublistItems(
  words: string,
  checked: boolean | null,
  kids: readonly GfmItem[] = []
): readonly GfmItem[] {
  return [
    ["Zero", null, 1, false],
    ["Alpha", "Zero", 2, false],
    ["", "Zero", 2, null],
    [words, "Zero", 2, checked],
    ...kids,
    ["Bravo", null, 1, true],
  ];
}

/** The items GFM reads where the newline key left a plain empty item before a task's box at the
 *  first level: the item that keeps the box holds `words`. */
function firstLevelItems(words: string, checked: boolean | null): readonly GfmItem[] {
  return [
    ["", null, 1, null],
    [words, null, 1, checked],
  ];
}

// A task's box alone on such a line is an empty task, as the editor holds it, which has one place,
// where a caret anywhere on the line stands. The editor's Enter there leaves the item empty, with
// no box, and makes a new task of what the item held, which keeps an empty first paragraph and gets
// the caret there. So the line left is a plain empty item, and the new item takes the box and the
// item's later blocks, a quote, a sublist, fenced code or a heading right under the box line, with
// the caret after the box, where `Zed` typed is the checked task's words before them, as in the
// editor. The server writes that new item with no box, as `- > q`, since Markdown cannot write an
// empty first paragraph before a later block; the box writes the empty task as `- [x] `, so that
// the words typed after the box are the task's. GFM reads the editor's items after the key and
// once `Zed` is typed. `|` marks the caret after the key.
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
      const after = `- [ ] Zero\n  - [ ] Alpha\n  - \n  - [x] |\n${later}\n- [x] Bravo`;
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressNewline(before, at)).toEqual({ caret, text });
      expect(gfmItems(text)).toEqual(sublistItems("[x]", null, kids("[x]")));
      expect(gfmItems(typeZed(text, caret))).toEqual(sublistItems("Zed", true, kids("Zed")));
    });
  }
}

// Where blank lines and then a paragraph follow the box, they stay as they are, as any later block
// does: wherever the caret stands on the box's line, the line left is a plain empty item, and the
// new item keeps the box's line, the blank lines and the paragraph as they were written, with the
// caret after the box. The editor's new task holds that paragraph after an empty first one, which
// Markdown cannot write, and its stored Markdown drops the box and the blank lines, as `- more`;
// the box keeps them, and GFM reads the box alone as words until words follow it after a space. A
// box with no space after it gets one, a tab or spaces after it stay, and the caret goes after
// them, so `Zed` typed there is the task's words, `[ ]` or `[x]`, with the paragraph after them in
// the same item, as the editor holds them, in a sublist, at the first level, under a number and in
// a quote alike. GFM reads the items after the key and once `Zed` is typed (`items`): the item
// that keeps the box holds the words `kept` after the key, and `typed` with the box `checked` once
// `Zed` is typed, and the paragraph after them (`blockWords`). `|` marks the caret after the key.
for (const [before, carets, after, items, [kept, typed, checked]] of [
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [x] \n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32, 33],
    "- [ ] Zero\n  - [ ] Alpha\n  - \n  - [x] |\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[x]", "Zed", true],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32, 33],
    "- [ ] Zero\n  - [ ] Alpha\n  - \n  - [ ] |\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[ ]", "Zed", false],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [x]\n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32],
    "- [ ] Zero\n  - [ ] Alpha\n  - \n  - [x] |\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[x]", "Zed", true],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [ ]\n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32],
    "- [ ] Zero\n  - [ ] Alpha\n  - \n  - [ ] |\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[ ]", "Zed", false],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [x]\t\n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32, 33],
    "- [ ] Zero\n  - [ ] Alpha\n  - \n  - [x]\t|\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[x]", "Zed", true],
  ],
  [
    "- [ ] Zero\n  - [ ] Alpha\n  - [x] \n\n\n    more\n- [x] Bravo",
    [25, 26, 27, 28, 29, 30, 31, 32, 33],
    "- [ ] Zero\n  - [ ] Alpha\n  - \n  - [x] |\n\n\n    more\n- [x] Bravo",
    sublistItems,
    ["[x]", "Zed", true],
  ],
  [
    "- [x] \n\n  more",
    [0, 1, 2, 3, 4, 5, 6],
    "- \n- [x] |\n\n  more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
  [
    "- [x]\n\n  more",
    [0, 1, 2, 3, 4, 5],
    "- \n- [x] |\n\n  more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
  [
    "1. [x] \n\n   more",
    [0, 1, 2, 3, 4, 5, 6, 7],
    "1. \n2. [x] |\n\n   more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
  [
    "1. [ ]\n\n   more",
    [0, 1, 2, 3, 4, 5, 6],
    "1. \n2. [ ] |\n\n   more",
    firstLevelItems,
    ["[ ]", "Zed", false],
  ],
  [
    "> - [x] \n>\n>   more",
    [0, 1, 2, 3, 4, 5, 6, 7, 8],
    "> - \n> - [x] |\n>\n>   more",
    firstLevelItems,
    ["[x]", "Zed", true],
  ],
  [
    "> - [x]\n>\n>   more",
    [0, 1, 2, 3, 4, 5, 6, 7],
    "> - \n> - [x] |\n>\n>   more",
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
      for (const [markdown, words] of [
        [text, kept],
        [zed, typed],
      ] as const) {
        const item = firstItem(gfmTree(markdown), (node) => itemWords(node) === words);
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
// wider one moves the item's later lines right with it. A task's box alone on the marker line goes
// to the new item with the words, at the start of those words too, and the item left is a plain
// empty item, as the editor stores it: one that opens right after a paragraph, which an empty item
// cannot interrupt, gets a blank line before it, and a line of markers it ends, which would read as
// a thematic break, takes the other bullet. GFM reads the editor's items and words after the key
// (`items`) and once `Zed` is typed at the caret (`typed`). `|` marks the caret after the key.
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
    "- [ ] Zero\n  - [ ] Alpha\n  - \n  - [x] |more\n    even\n- [x] Bravo",
    [
      ["Zero", null, 1, false],
      ["Alpha", "Zero", 2, false],
      ["", "Zero", 2, null],
      ["more\neven", "Zero", 2, true],
      ["Bravo", null, 1, true],
    ],
    [
      ["Zero", null, 1, false],
      ["Alpha", "Zero", 2, false],
      ["", "Zero", 2, null],
      ["Zedmore\neven", "Zero", 2, true],
      ["Bravo", null, 1, true],
    ],
  ],
  [
    "- [x]\n  words",
    [0, 5, 8],
    "- \n- [x] |words",
    [
      ["", null, 1, null],
      ["words", null, 1, true],
    ],
    [
      ["", null, 1, null],
      ["Zedwords", null, 1, true],
    ],
  ],
  [
    "- [ ]\n  words",
    [0, 5],
    "- \n- [ ] |words",
    [
      ["", null, 1, null],
      ["words", null, 1, false],
    ],
    [
      ["", null, 1, null],
      ["Zedwords", null, 1, false],
    ],
  ],
  [
    "Para\n- [ ]\n  words",
    [5, 10, 13],
    "Para\n\n- \n- [ ] |words",
    [
      ["", null, 1, null],
      ["words", null, 1, false],
    ],
    [
      ["", null, 1, null],
      ["Zedwords", null, 1, false],
    ],
  ],
  [
    "- - - [ ]\n      words",
    [9, 16],
    "- - * \n    * [ ] |words",
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["words", "", 3, false],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["Zedwords", "", 3, false],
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
// editor's parser does, so the newline key on its marker line splits the item at the start of
// those words as for `[x]`: the box goes with them, and the item left is a plain empty item.
test("the newline key on an uppercase box before words on the next line keeps it a task's box", () => {
  expect(pressNewline("- [X]\n  words", 0)).toEqual({ caret: 9, text: "- \n- [X] words" });
  expect(gfmItems("- \n- [X] words")).toEqual([
    ["", null, 1, null],
    ["words", null, 1, true],
  ]);
});
