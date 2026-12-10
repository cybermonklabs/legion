/**
 * The newline key on an empty item: at the first level it ends the list, on the last item of a
 * sublist it moves the item out, with the parent's later blocks and their code, in the middle of
 * a sublist it leaves a paragraph of the parent, and on a blank marker line of an item that holds
 * more it splits the item.
 */

import { expect, test } from "bun:test";

import {
  blockWords,
  firstItem,
  gfmItems,
  gfmTree,
  type MarkdownNode,
} from "../../__tests__/markdown-list-items";
import { listBlocks, pressNewline, typeZed } from "./textarea-list-fixture";

/** The blocks GFM reads in the first list item of `markdown`, in order: each paragraph as its
 *  words, a task's box not among them, and each other block as its type. */
function firstItemBlocks(markdown: string): readonly string[] {
  return blockWords(firstItem(gfmTree(markdown)));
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
    "- [x] One\n  - [X]",
    17,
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
// of the list. The editor's Enter lifts the item and puts those blocks in an item of their own
// right after it, as ProseMirror's lift does, an item that copies the parent: of the parent's
// list, with a task parent's box, as GFM reads one, before a paragraph. So does the newline key,
// wherever the caret stands on the line, and where the empty item's marker follows its parent's
// on the line too: the blocks' first line takes the next marker of the moved item's list, or of
// the parent's where the moved item goes on no list of the parent's kind, and the blank lines
// between the moved item and them go, and those before the moved item where it goes on the
// parent's list, so no blank line separates it from the item before it. GFM reads the editor's
// items (`items`); `Zed` typed at the caret goes into the moved item (`typed`), and the blocks
// stay an item of their own in Charlie's list (`blocks`).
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
    "- Alpha\n- Echo\n\n    - Kid\n    - \n\n  Para\n- Charlie",
    32,
    "- Alpha\n- Echo\n\n    - Kid\n- \n- Para\n- Charlie",
    28,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Kid", "Echo", 2, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Kid", "Echo", 2, null],
      ["Zed", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [["Alpha"], ["Echo", "list"], ["Zed"], ["Para"], ["Charlie"]],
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

// An item is empty only when it holds nothing beyond its marker line. On a blank marker line
// whose item holds more, nothing after the marker but maybe a task's box, the newline key splits
// the item as the editor's Enter does: the line keeps an empty item, and the new item of the same
// list takes the box, checked or not, and everything the item held. The caret ends at the end of
// the new item's marker line, after its box.
for (const [before, after, caret, items] of [
  [
    "- [ ]\n  words",
    "- \n- [ ]\n  words",
    8,
    [
      ["", null, 1, null],
      ["words", null, 1, false],
    ],
  ],
  [
    "- [x]\n  words",
    "- \n- [x]\n  words",
    8,
    [
      ["", null, 1, null],
      ["words", null, 1, true],
    ],
  ],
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
