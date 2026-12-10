import { expect, test } from "bun:test";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import {
  blockWords,
  firstItem,
  gfmItems,
  itemWords,
  type MarkdownNode,
  markdownItems,
} from "../../__tests__/markdown-list-items";
import { applyListKey, itemDepth, itemRuns, standInExecCommand } from "./textarea-list-fixture";
import { textareaListNewline } from "./textarea-list-keys";
import { listNewlineEdit } from "./textarea-list-newline";
import { listTypingEdit } from "./textarea-list-typing";

/** The text and caret after the newline key with the caret at `caret`, or undefined where the
 *  key is the browser's own newline. */
function pressNewline(text: string, caret = text.length) {
  const edit = listNewlineEdit(text, caret);
  if (edit === undefined) return undefined;
  return { caret: edit.caret, text: text.slice(0, edit.start) + edit.text + text.slice(edit.end) };
}

/** The text after the newline key with the caret at `caret`, or undefined where the key is the
 *  browser's own newline. */
function applyNewline(text: string, caret = text.length): string | undefined {
  return pressNewline(text, caret)?.text;
}

/** `text` with `Zed` typed at `caret`, where the newline key left the caret. */
function typeZed(text: string, caret: number): string {
  return `${text.slice(0, caret)}Zed${text.slice(caret)}`;
}

/** `text` with `More` typed at `caret`, where the newline key left the caret: the edit of the
 *  two-marker typing rule where it takes the words (`listTypingEdit`), the browser's own typing
 *  anywhere else. */
function typeMore(text: string, caret: number): string {
  const typing = listTypingEdit(text, caret, "More");
  if (typing === undefined) return `${text.slice(0, caret)}More${text.slice(caret)}`;
  return text.slice(0, typing.start) + typing.text + text.slice(typing.end);
}

/** `markdown` as GFM reads it, with its task items: a task's box is none of its item's words. */
function gfmTree(markdown: string): MarkdownNode {
  return fromMarkdown(markdown, {
    extensions: [gfmTaskListItem()],
    mdastExtensions: [gfmTaskListItemFromMarkdown()],
  });
}

/** The blocks GFM reads in the first list item of `markdown`, in order: each paragraph as its
 *  words, a task's box not among them, and each other block as its type. */
function firstItemBlocks(markdown: string): readonly string[] {
  return blockWords(firstItem(gfmTree(markdown)));
}

/** The blocks GFM reads in each item of the first list of `markdown` that holds an item whose own
 *  words are `words`, in order, as `firstItemBlocks` reads them, or none where no list holds one. */
function listBlocks(markdown: string, words: string): readonly (readonly string[])[] {
  const lists = (node: MarkdownNode): MarkdownNode[] => [
    ...(node.type === "list" ? [node] : []),
    ...(node.children ?? []).flatMap(lists),
  ];
  const list = lists(gfmTree(markdown)).find((node) =>
    node.children?.some((item) => itemWords(item) === words)
  );
  return list?.children?.map(blockWords) ?? [];
}

// The newline key at the end of a list item's line starts the next item of the same list, with
// the same indent and kind of marker: a number counts on, and a task, checked or not, is followed
// by an empty box. An item's later lines stay after the new item, where they were unless the
// number grows wider or they are lazy (below). Where an item's marker follows another's on one
// line, the words are the inner item's, and the new item is the next of the inner item's list.
for (const [before, caret, after] of [
  ["- One", 5, "- One\n- "],
  ["* One", 5, "* One\n* "],
  ["+ One", 5, "+ One\n+ "],
  ["-   One", 7, "-   One\n-   "],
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

// At the start of an item's words, or before them on its line, where the editor has no place and
// reads the caret at the start of the words (the line's start, the indent, a quote prefix, the
// marker, its padding or a task's box), the newline key splits the item at that start: the item
// before the caret is left empty, and the new item takes all the words. A task's box stays with
// its words, and the emptied item gets the empty box, as the editor's Enter leaves them. An item
// with nothing after its marker cannot interrupt a paragraph, so where the emptied item opens its
// list right after one, a blank line goes before it. The caret ends at the start of the words.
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
] as const) {
  test(`the newline key splits an item at the start of its words: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// A line of list markers whose last item is empty, as the newline key at the start of an inner
// item's words leaves the markers before them, cannot interrupt a paragraph either: right after
// a paragraph's line, which the line's first item's list opens after, GFM reads the markers as
// more of the paragraph's words. So a blank line, inside the line's quotes, goes before it there
// too, as before a single emptied marker. The caret ends at the start of the words the new item
// takes, Bravo's, or, for a middle item of three markers, before the inner marker, where `More`
// typed goes into the new item, which holds the sublist (`listTypingEdit`). After an item's line
// at the first level the line can start, and where the emptied item keeps a box the box is words
// that can interrupt the paragraph: neither gets a blank line. GFM reads the editor's items after
// the key (`items`), and after `More` typed at the caret (`typed`).
for (const [before, at, after, caret, items, typed] of [
  [
    "- Alpha\n  - - Bravo\n  - Charlie\n- Delta",
    14,
    "- Alpha\n\n  - - \n    - Bravo\n  - Charlie\n- Delta",
    22,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["MoreBravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  - - Bravo\n  - Charlie\n- Delta",
    13,
    "- Alpha\n\n  - - \n    - Bravo\n  - Charlie\n- Delta",
    22,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["MoreBravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
  ],
  [
    "> - Alpha\n>   - - Bravo\n>   - Charlie\n> - Delta",
    18,
    "> - Alpha\n>\n>   - - \n>     - Bravo\n>   - Charlie\n> - Delta",
    29,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["MoreBravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
  ],
  [
    "1. Alpha\n   1. 1. Bravo\n   2. Charlie",
    18,
    "1. Alpha\n\n   1. 1. \n      2. Bravo\n   2. Charlie",
    29,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["MoreBravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
    ],
  ],
  [
    "- [ ] Alpha\n  - - Bravo\n  - [ ] Charlie\n- [ ] Delta",
    18,
    "- [ ] Alpha\n\n  - - \n    - Bravo\n  - [ ] Charlie\n- [ ] Delta",
    26,
    [
      ["Alpha", null, 1, false],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
      ["Charlie", "Alpha", 2, false],
      ["Delta", null, 1, false],
    ],
    [
      ["Alpha", null, 1, false],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["MoreBravo", "", 3, null],
      ["Charlie", "Alpha", 2, false],
      ["Delta", null, 1, false],
    ],
  ],
  [
    "Para\n- - Bravo",
    9,
    "Para\n\n- - \n  - Bravo",
    15,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["MoreBravo", "", 2, null],
    ],
  ],
  [
    "> Para\n> - - Bravo",
    13,
    "> Para\n>\n> - - \n>   - Bravo",
    22,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["MoreBravo", "", 2, null],
    ],
  ],
  [
    "- Alpha\n  - - - Bravo",
    16,
    "- Alpha\n\n  - - * \n      * Bravo",
    26,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["Bravo", "", 4, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["MoreBravo", "", 4, null],
    ],
  ],
  [
    "- Alpha\n  - - - Bravo",
    13,
    "- Alpha\n\n  - - \n    - - Bravo",
    22,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["", "", 3, null],
      ["Bravo", "", 4, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["More", "", 3, null],
      ["Bravo", "More", 4, null],
    ],
  ],
  [
    "- Alpha\n- - Bravo",
    12,
    "- Alpha\n- - \n  - Bravo",
    17,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["MoreBravo", "", 2, null],
    ],
  ],
  [
    "- Alpha\n  - - [ ] Bravo",
    14,
    "- Alpha\n  - - [ ] \n    - [ ] Bravo",
    29,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["[ ]", "", 3, null],
      ["Bravo", "", 3, false],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["[ ]", "", 3, null],
      ["MoreBravo", "", 3, false],
    ],
  ],
] as const) {
  test(`the newline key keeps a line of markers it leaves after a paragraph apart from it: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeMore(after, caret))).toEqual(typed);
  });
}

// The outer of two markers that share a line opens its item with no words, and the editor gives
// that item one place, before the inner item: a caret at the line's start or right after the
// first marker stands there, and only a caret past it, in the inner marker, stands at the inner
// item's words. So the newline key there splits the outer item, as the editor's Enter does: the
// line keeps an empty item, and the new item takes the inner one.
test("the newline key before an inner marker splits the outer item", () => {
  for (const at of [0, 2]) {
    expect(pressNewline("- - Bravo", at)).toEqual({ caret: 5, text: "- \n- - Bravo" });
  }
  expect(gfmItems("- \n- - Bravo")).toEqual([
    ["", null, 1, null],
    ["", null, 1, null],
    ["Bravo", "", 2, null],
  ]);
});

// On an empty inner item, whose marker follows another's on its line, the caret stands in the
// inner item, and the newline key acts on it, as the editor's Enter does: the last item of its
// list moves out one level, after the item it stood in, which is left empty, as Shift+Tab moves
// it, and the caret ends at the end of its moved marker line. Any other inner item loses its
// marker, and the line is the marker line of the item it stood in, which goes on holding the
// rest of the list: the caret ends where that marker was, so the words typed there are that
// item's.
for (const [before, at, after, caret, items, typed] of [
  [
    "- - ",
    4,
    "-\n- ",
    4,
    [
      ["", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "1. - ",
    5,
    "1.\n- ",
    5,
    [
      ["", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- 1. ",
    5,
    "-\n1. ",
    5,
    [
      ["", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "> - - ",
    6,
    "> -\n> - ",
    8,
    [
      ["", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- - \n  - B",
    4,
    "- \n  - B",
    2,
    [
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
    [
      ["Zed", null, 1, null],
      ["B", "Zed", 2, null],
    ],
  ],
] as const) {
  test(`the newline key on an empty inner item acts on that item: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// On a line of three markers the newline key at the start of the words splits the innermost item
// and leaves the line with only its markers. Three or more of one bullet with blanks between are a
// thematic break to CommonMark, which would read no item there, and the next line as code. So the
// innermost list takes the other bullet, `*` for `-` and `-` for `*`, on that line, on the new
// marker and on each later item, and GFM reads the items the editor's Enter makes: three empty
// items, one in another, and the words in a new item of the innermost list. A line that keeps
// words, or whose markers are not three of one bullet, keeps its bullets.
for (const [before, at, after, caret, items, typed] of [
  [
    "- - - Bravo",
    6,
    "- - * \n    * Bravo",
    13,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["ZedBravo", "", 3, null],
    ],
  ],
  [
    "- - - Bravo",
    5,
    "- - * \n    * Bravo",
    13,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["ZedBravo", "", 3, null],
    ],
  ],
  [
    "* * * Bravo",
    6,
    "* * - \n    - Bravo",
    13,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["ZedBravo", "", 3, null],
    ],
  ],
  [
    "-   - - B",
    8,
    "-   - * \n      * B",
    17,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["B", "", 3, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["ZedB", "", 3, null],
    ],
  ],
  [
    "- - - Bravo\n    - Charlie",
    6,
    "- - * \n    * Bravo\n    * Charlie",
    13,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
      ["Charlie", "", 3, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["ZedBravo", "", 3, null],
      ["Charlie", "", 3, null],
    ],
  ],
  [
    "> - - - Bravo",
    8,
    "> - - * \n>     * Bravo",
    17,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["ZedBravo", "", 3, null],
    ],
  ],
  [
    "- - - Bravo",
    8,
    "- - - Br\n    - avo",
    15,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Br", "", 3, null],
      ["avo", "", 3, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Br", "", 3, null],
      ["Zedavo", "", 3, null],
    ],
  ],
  [
    "- * * Bravo",
    6,
    "- * * \n    * Bravo",
    13,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["ZedBravo", "", 3, null],
    ],
  ],
] as const) {
  test(`the newline key keeps a line of three markers from reading as a thematic break: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// Inside inline markup the newline key splits the item as the editor's Enter does, which leaves
// the words on each side of the caret with the marks they had. Each mark the caret stands in, of
// strong, emphasis, strikethrough, a link, a full reference link and a code span, closes before
// the new line and opens again after the new marker, so GFM reads each item's words with the
// editor's marks, and a link as two links to the same address: a full reference link's two parts
// keep its label. Strong, emphasis and strikethrough cannot close after a space or open before
// one, so at a space the marks close before it and open again after the spaces after the caret,
// which go after the new marker, outside the marks, where the editor's stored Markdown puts them
// and GFM reads them as the marker's padding. A caret right after a space leaves that space after
// the closing delimiters, at the end of the line. A code span keeps its spaces.
// The caret ends after the markup opened again, so the words typed next take its marks, as in the
// editor; the editor's code mark does not reach the words typed before it, so the caret ends
// before a code span's backtick. Before the spaces the caret ends right after the new marker, as
// the editor's ends before them, so the words typed there go before the spaces, outside the marks
// the editor's typing there takes.
for (const [before, at, after, caret, items, typed] of [
  [
    "- **Bold text**",
    8,
    "- **Bold**\n-  **text**",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
    ],
    [
      [null, [["Bold", "strong"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "strong"],
        ],
      ],
    ],
  ],
  [
    "- **Bold text**",
    6,
    "- **Bo**\n- **ld text**",
    13,
    [
      [null, [["Bo", "strong"]]],
      [null, [["ld text", "strong"]]],
    ],
    [
      [null, [["Bo", "strong"]]],
      [null, [["Zedld text", "strong"]]],
    ],
  ],
  [
    "- *em text*",
    5,
    "- *em*\n-  *text*",
    9,
    [
      [null, [["em", "emphasis"]]],
      [null, [["text", "emphasis"]]],
    ],
    [
      [null, [["em", "emphasis"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "emphasis"],
        ],
      ],
    ],
  ],
  [
    "- *em text*",
    4,
    "- *e*\n- *m text*",
    9,
    [
      [null, [["e", "emphasis"]]],
      [null, [["m text", "emphasis"]]],
    ],
    [
      [null, [["e", "emphasis"]]],
      [null, [["Zedm text", "emphasis"]]],
    ],
  ],
  [
    "- ~~del text~~",
    7,
    "- ~~del~~\n-  ~~text~~",
    12,
    [
      [null, [["del", "delete"]]],
      [null, [["text", "delete"]]],
    ],
    [
      [null, [["del", "delete"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "delete"],
        ],
      ],
    ],
  ],
  [
    "- ~~del text~~",
    5,
    "- ~~d~~\n- ~~el text~~",
    12,
    [
      [null, [["d", "delete"]]],
      [null, [["el text", "delete"]]],
    ],
    [
      [null, [["d", "delete"]]],
      [null, [["Zedel text", "delete"]]],
    ],
  ],
  [
    "- [link text](https://example.com)",
    7,
    "- [link](https://example.com)\n-  [text](https://example.com)",
    32,
    [
      [null, [["link", "link https://example.com"]]],
      [null, [["text", "link https://example.com"]]],
    ],
    [
      [null, [["link", "link https://example.com"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "link https://example.com"],
        ],
      ],
    ],
  ],
  [
    "- [link text](https://example.com)",
    5,
    "- [li](https://example.com)\n- [nk text](https://example.com)",
    31,
    [
      [null, [["li", "link https://example.com"]]],
      [null, [["nk text", "link https://example.com"]]],
    ],
    [
      [null, [["li", "link https://example.com"]]],
      [null, [["Zednk text", "link https://example.com"]]],
    ],
  ],
  [
    "- `code text`",
    7,
    "- `code`\n- ` text`",
    11,
    [
      [null, [["code", "inlineCode"]]],
      [null, [[" text", "inlineCode"]]],
    ],
    [
      [null, [["code", "inlineCode"]]],
      [
        null,
        [
          ["Zed", ""],
          [" text", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- `code text`",
    5,
    "- `co`\n- `de text`",
    9,
    [
      [null, [["co", "inlineCode"]]],
      [null, [["de text", "inlineCode"]]],
    ],
    [
      [null, [["co", "inlineCode"]]],
      [
        null,
        [
          ["Zed", ""],
          ["de text", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- **a *b c* d**",
    8,
    "- **a *b***\n-  ***c* d**",
    14,
    [
      [
        null,
        [
          ["a ", "strong"],
          ["b", "emphasis+strong"],
        ],
      ],
      [
        null,
        [
          ["c", "emphasis+strong"],
          [" d", "strong"],
        ],
      ],
    ],
    [
      [
        null,
        [
          ["a ", "strong"],
          ["b", "emphasis+strong"],
        ],
      ],
      [
        null,
        [
          ["Zed ", ""],
          ["c", "emphasis+strong"],
          [" d", "strong"],
        ],
      ],
    ],
  ],
  [
    "- [x] **Bold text**",
    10,
    "- [x] **Bo**\n- [ ] **ld text**",
    21,
    [
      [true, [["Bo", "strong"]]],
      [false, [["ld text", "strong"]]],
    ],
    [
      [true, [["Bo", "strong"]]],
      [false, [["Zedld text", "strong"]]],
    ],
  ],
  [
    "- **Bold** text",
    8,
    "- **Bold**\n-  text",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", ""]]],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["Zed text", ""]]],
    ],
  ],
  [
    "- **Bold text**",
    9,
    "- **Bold** \n- **text**",
    16,
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["Zedtext", "strong"]]],
    ],
  ],
  [
    "- [link text][ref]\n\n[ref]: https://example.com",
    7,
    "- [link][ref]\n-  [text][ref]\n\n[ref]: https://example.com",
    16,
    [
      [null, [["link", "linkReference"]]],
      [null, [["text", "linkReference"]]],
    ],
    [
      [null, [["link", "linkReference"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "linkReference"],
        ],
      ],
    ],
  ],
  [
    "- [link text][ref]\n\n[ref]: https://example.com",
    8,
    "- [link][ref] \n- [text][ref]\n\n[ref]: https://example.com",
    18,
    [
      [null, [["link", "linkReference"]]],
      [null, [["text", "linkReference"]]],
    ],
    [
      [null, [["link", "linkReference"]]],
      [null, [["Zedtext", "linkReference"]]],
    ],
  ],
  [
    "- [ref text][r]\n\n[r]: https://example.com",
    5,
    "- [re][r]\n- [f text][r]\n\n[r]: https://example.com",
    13,
    [
      [null, [["re", "linkReference"]]],
      [null, [["f text", "linkReference"]]],
    ],
    [
      [null, [["re", "linkReference"]]],
      [null, [["Zedf text", "linkReference"]]],
    ],
  ],
  [
    "- Alpha [ref text][r]\n\n[r]: https://example.com",
    13,
    "- Alpha [ref][r] \n- [text][r]\n\n[r]: https://example.com",
    21,
    [
      [
        null,
        [
          ["Alpha ", ""],
          ["ref", "linkReference"],
        ],
      ],
      [null, [["text", "linkReference"]]],
    ],
    [
      [
        null,
        [
          ["Alpha ", ""],
          ["ref", "linkReference"],
        ],
      ],
      [null, [["Zedtext", "linkReference"]]],
    ],
  ],
] as const) {
  test(`the newline key closes and opens again the markup it splits: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(itemRuns(after)).toEqual(items);
    expect(itemRuns(typeZed(after, caret))).toEqual(typed);
  });
}

// GFM's mark flanking uses Unicode whitespace too: it stays outside the closed and reopened
// marks, but only leading ASCII spaces and tabs widen marker padding. A Unicode space starts the
// new item's words and moves no later line; an ASCII blank after it is words too. A code span
// keeps both kinds of whitespace inside the code.
// The spaces after the caret in marked words go after the new marker and before the marks opened
// again, and the caret ends before them, as between plain words: they widen the marker's padding,
// so the item's child list moves right as far and stays in the new item, before and after typing,
// as the editor keeps it. GFM reads the spaces as padding, where the editor's words start with
// them inside the marks. The words typed there go before the spaces and outside the marks, where
// the editor's take the marks: the one way the box's words differ from the editor's. After a
// task's new box the spaces are the task's words, and move nothing. Padding of five columns or more
// is one column to CommonMark, so there the spaces go, nothing moves, and the caret ends after the
// marks opened again, where the words typed take them, as the editor's do.
for (const [before, at, after, caret, items, runs, typed, typedRuns] of [
  [
    "- **Bold text**\n  - Kid",
    8,
    "- **Bold**\n-  **text**\n   - Kid",
    13,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["Zed ", null, 1, null],
      ["Kid", "Zed ", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "strong"],
        ],
      ],
      [null, [["Kid", ""]]],
    ],
  ],
  ...(["\u00a0", "\u3000"] as const).flatMap(
    (space) =>
      [
        [
          `- **Bold${space}text**\n  - Kid`,
          8,
          `- **Bold**\n- ${space}**text**\n  - Kid`,
          13,
          [
            ["", null, 1, null],
            [space, null, 1, null],
            ["Kid", space, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [space, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
          [
            ["", null, 1, null],
            [`Zed${space}`, null, 1, null],
            ["Kid", `Zed${space}`, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`Zed${space}`, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
        [
          `- **Bold${space}text**\n  - Kid`,
          9,
          `- **Bold**${space}\n- **text**\n  - Kid`,
          16,
          [
            [space, null, 1, null],
            ["", null, 1, null],
            ["Kid", "", 2, null],
          ],
          [
            [
              null,
              [
                ["Bold", "strong"],
                [space, ""],
              ],
            ],
            [null, [["text", "strong"]]],
            [null, [["Kid", ""]]],
          ],
          [
            [space, null, 1, null],
            ["", null, 1, null],
            ["Kid", "", 2, null],
          ],
          [
            [
              null,
              [
                ["Bold", "strong"],
                [space, ""],
              ],
            ],
            [null, [["Zedtext", "strong"]]],
            [null, [["Kid", ""]]],
          ],
        ],
      ] as const
  ),
  [
    "- *em text*\n  - Kid",
    5,
    "- *em*\n-  *text*\n   - Kid",
    9,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["em", "emphasis"]]],
      [null, [["text", "emphasis"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["Zed ", null, 1, null],
      ["Kid", "Zed ", 2, null],
    ],
    [
      [null, [["em", "emphasis"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "emphasis"],
        ],
      ],
      [null, [["Kid", ""]]],
    ],
  ],
  ...(["\u00a0", "\u3000"] as const).flatMap(
    (space) =>
      [
        [
          `- *em${space}text*\n  - Kid`,
          5,
          `- *em*\n- ${space}*text*\n  - Kid`,
          9,
          [
            ["", null, 1, null],
            [space, null, 1, null],
            ["Kid", space, 2, null],
          ],
          [
            [null, [["em", "emphasis"]]],
            [
              null,
              [
                [space, ""],
                ["text", "emphasis"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
          [
            ["", null, 1, null],
            [`Zed${space}`, null, 1, null],
            ["Kid", `Zed${space}`, 2, null],
          ],
          [
            [null, [["em", "emphasis"]]],
            [
              null,
              [
                [`Zed${space}`, ""],
                ["text", "emphasis"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
        [
          `- *em${space}text*\n  - Kid`,
          6,
          `- *em*${space}\n- *text*\n  - Kid`,
          11,
          [
            [space, null, 1, null],
            ["", null, 1, null],
            ["Kid", "", 2, null],
          ],
          [
            [
              null,
              [
                ["em", "emphasis"],
                [space, ""],
              ],
            ],
            [null, [["text", "emphasis"]]],
            [null, [["Kid", ""]]],
          ],
          [
            [space, null, 1, null],
            ["", null, 1, null],
            ["Kid", "", 2, null],
          ],
          [
            [
              null,
              [
                ["em", "emphasis"],
                [space, ""],
              ],
            ],
            [null, [["Zedtext", "emphasis"]]],
            [null, [["Kid", ""]]],
          ],
        ],
      ] as const
  ),
  [
    "- ~~del text~~\n  - Kid",
    7,
    "- ~~del~~\n-  ~~text~~\n   - Kid",
    12,
    [
      ["~~del~~", null, 1, null],
      ["~~text~~", null, 1, null],
      ["Kid", "~~text~~", 2, null],
    ],
    [
      [null, [["del", "delete"]]],
      [null, [["text", "delete"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["~~del~~", null, 1, null],
      ["Zed ~~text~~", null, 1, null],
      ["Kid", "Zed ~~text~~", 2, null],
    ],
    [
      [null, [["del", "delete"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "delete"],
        ],
      ],
      [null, [["Kid", ""]]],
    ],
  ],
  ...(["\u00a0", "\u3000"] as const).flatMap(
    (space) =>
      [
        [
          `- ~~del${space}text~~\n  - Kid`,
          7,
          `- ~~del~~\n- ${space}~~text~~\n  - Kid`,
          12,
          [
            ["~~del~~", null, 1, null],
            [`${space}~~text~~`, null, 1, null],
            ["Kid", `${space}~~text~~`, 2, null],
          ],
          [
            [null, [["del", "delete"]]],
            [
              null,
              [
                [space, ""],
                ["text", "delete"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
          [
            ["~~del~~", null, 1, null],
            [`Zed${space}~~text~~`, null, 1, null],
            ["Kid", `Zed${space}~~text~~`, 2, null],
          ],
          [
            [null, [["del", "delete"]]],
            [
              null,
              [
                [`Zed${space}`, ""],
                ["text", "delete"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
        [
          `- ~~del${space}text~~\n  - Kid`,
          8,
          `- ~~del~~${space}\n- ~~text~~\n  - Kid`,
          15,
          [
            [`~~del~~${space}`, null, 1, null],
            ["~~text~~", null, 1, null],
            ["Kid", "~~text~~", 2, null],
          ],
          [
            [
              null,
              [
                ["del", "delete"],
                [space, ""],
              ],
            ],
            [null, [["text", "delete"]]],
            [null, [["Kid", ""]]],
          ],
          [
            [`~~del~~${space}`, null, 1, null],
            ["~~Zedtext~~", null, 1, null],
            ["Kid", "~~Zedtext~~", 2, null],
          ],
          [
            [
              null,
              [
                ["del", "delete"],
                [space, ""],
              ],
            ],
            [null, [["Zedtext", "delete"]]],
            [null, [["Kid", ""]]],
          ],
        ],
      ] as const
  ),
  [
    "- [link text](https://example.com)\n  - Kid",
    7,
    "- [link](https://example.com)\n-  [text](https://example.com)\n   - Kid",
    32,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["link", "link https://example.com"]]],
      [null, [["text", "link https://example.com"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["Zed ", null, 1, null],
      ["Kid", "Zed ", 2, null],
    ],
    [
      [null, [["link", "link https://example.com"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "link https://example.com"],
        ],
      ],
      [null, [["Kid", ""]]],
    ],
  ],
  [
    "1. **Bold text**\n   - Kid",
    9,
    "1. **Bold**\n2.  **text**\n    - Kid",
    15,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["Zed ", null, 1, null],
      ["Kid", "Zed ", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "strong"],
        ],
      ],
      [null, [["Kid", ""]]],
    ],
  ],
  [
    "> - **Bold text**\n>   - Kid",
    10,
    "> - **Bold**\n> -  **text**\n>    - Kid",
    17,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["Zed ", null, 1, null],
      ["Kid", "Zed ", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [
        null,
        [
          ["Zed ", ""],
          ["text", "strong"],
        ],
      ],
      [null, [["Kid", ""]]],
    ],
  ],
  [
    "- [ ] **Bold text**\n  - Kid",
    12,
    "- [ ] **Bold**\n- [ ]  **text**\n  - Kid",
    21,
    [
      ["", null, 1, false],
      [" ", null, 1, false],
      ["Kid", " ", 2, null],
    ],
    [
      [false, [["Bold", "strong"]]],
      [
        false,
        [
          [" ", ""],
          ["text", "strong"],
        ],
      ],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, false],
      ["Zed ", null, 1, false],
      ["Kid", "Zed ", 2, null],
    ],
    [
      [false, [["Bold", "strong"]]],
      [
        false,
        [
          ["Zed ", ""],
          ["text", "strong"],
        ],
      ],
      [null, [["Kid", ""]]],
    ],
  ],
  ...(["\u00a0", "\u3000"] as const).flatMap(
    (space) =>
      [
        [
          `- **Bold ${space}text**\n  - Kid`,
          8,
          `- **Bold**\n-  ${space}**text**\n   - Kid`,
          13,
          [
            ["", null, 1, null],
            [space, null, 1, null],
            ["Kid", space, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [space, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
          [
            ["", null, 1, null],
            [`Zed ${space}`, null, 1, null],
            ["Kid", `Zed ${space}`, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`Zed ${space}`, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
        [
          `- **Bold${space} text**\n  - Kid`,
          8,
          `- **Bold**\n- ${space} **text**\n  - Kid`,
          13,
          [
            ["", null, 1, null],
            [`${space} `, null, 1, null],
            ["Kid", `${space} `, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`${space} `, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
          [
            ["", null, 1, null],
            [`Zed${space} `, null, 1, null],
            ["Kid", `Zed${space} `, 2, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`Zed${space} `, ""],
                ["text", "strong"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
        [
          `- **Bold${space}\n  text**`,
          8,
          `- **Bold**\n- ${space}\n  **text**`,
          13,
          [
            ["", null, 1, null],
            [`${space}\n`, null, 1, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`${space}\n`, ""],
                ["text", "strong"],
              ],
            ],
          ],
          [
            ["", null, 1, null],
            [`Zed${space}\n`, null, 1, null],
          ],
          [
            [null, [["Bold", "strong"]]],
            [
              null,
              [
                [`Zed${space}\n`, ""],
                ["text", "strong"],
              ],
            ],
          ],
        ],
        [
          `- \`code${space}text\`\n  - Kid`,
          7,
          `- \`code\`\n- \`${space}text\`\n  - Kid`,
          11,
          [
            ["code", null, 1, null],
            [`${space}text`, null, 1, null],
            ["Kid", `${space}text`, 2, null],
          ],
          [
            [null, [["code", "inlineCode"]]],
            [null, [[`${space}text`, "inlineCode"]]],
            [null, [["Kid", ""]]],
          ],
          [
            ["code", null, 1, null],
            [`Zed${space}text`, null, 1, null],
            ["Kid", `Zed${space}text`, 2, null],
          ],
          [
            [null, [["code", "inlineCode"]]],
            [
              null,
              [
                ["Zed", ""],
                [`${space}text`, "inlineCode"],
              ],
            ],
            [null, [["Kid", ""]]],
          ],
        ],
      ] as const
  ),
  [
    "- **Bold    text**\n  - Kid",
    8,
    "- **Bold**\n- **text**\n  - Kid",
    15,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
      [null, [["Kid", ""]]],
    ],
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["Zedtext", "strong"]]],
      [null, [["Kid", ""]]],
    ],
  ],
] as const) {
  test(`the newline key before blanks in marked words keeps the item's later lines in the new item: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(itemRuns(after)).toEqual(runs);
    const zed = typeZed(after, caret);
    expect(gfmItems(zed)).toEqual(typed);
    expect(itemRuns(zed)).toEqual(typedRuns);
  });
}

// Between plain words the editor's Enter leaves the blanks after the caret at the start of the new
// item's words and its caret before them, so the words typed there go before the blanks. The box
// keeps the blanks after the new marker and ends the caret before them, where they widen the
// marker's padding and so the new item's content column: the item's later lines at or past that
// column move right as far and stay in the new item, as the editor keeps them, before and after
// typing. GFM reads the blanks as padding, where the editor's words start with them. Padding of
// five columns or more is one column to CommonMark, and the rest code, so there the blanks go and
// nothing moves; the words typed there run on into the next word, where the editor keeps the
// blanks. After a task's new box the blanks are the task's words to GFM, as in the editor, and
// move nothing. A line the item reads lazily goes on with the moved words.
for (const [before, at, after, caret, items, typed] of [
  [
    "- Bold text\n  - Kid",
    6,
    "- Bold\n-  text\n   - Kid",
    9,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text", null, 1, null],
      ["Kid", "Zed text", 2, null],
    ],
  ],
  [
    "1. Bold text\n   - Kid",
    7,
    "1. Bold\n2.  text\n    - Kid",
    11,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text", null, 1, null],
      ["Kid", "Zed text", 2, null],
    ],
  ],
  [
    "- [ ] Bold text\n      - Kid",
    10,
    "- [ ] Bold\n- [ ]  text\n      - Kid",
    17,
    [
      ["Bold", null, 1, false],
      [" text\n- Kid", null, 1, false],
    ],
    [
      ["Bold", null, 1, false],
      ["Zed text\n- Kid", null, 1, false],
    ],
  ],
  [
    "- [ ] Bold    text\n  - Kid",
    10,
    "- [ ] Bold\n- [ ]     text\n  - Kid",
    17,
    [
      ["Bold", null, 1, false],
      ["    text", null, 1, false],
      ["Kid", "    text", 2, null],
    ],
    [
      ["Bold", null, 1, false],
      ["Zed    text", null, 1, false],
      ["Kid", "Zed    text", 2, null],
    ],
  ],
  [
    "- Bold  text\n  - Kid",
    6,
    "- Bold\n-   text\n    - Kid",
    9,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed  text", null, 1, null],
      ["Kid", "Zed  text", 2, null],
    ],
  ],
  [
    "- Bold    text\n  - Kid",
    6,
    "- Bold\n- text\n  - Kid",
    9,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zedtext", null, 1, null],
      ["Kid", "Zedtext", 2, null],
    ],
  ],
  [
    "- Bold text\nlazy",
    6,
    "- Bold\n-  text\nlazy",
    9,
    [
      ["Bold", null, 1, null],
      ["text\nlazy", null, 1, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text\nlazy", null, 1, null],
    ],
  ],
  [
    "> - Bold text\n>   - Kid",
    8,
    "> - Bold\n> -  text\n>    - Kid",
    13,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text", null, 1, null],
      ["Kid", "Zed text", 2, null],
    ],
  ],
] as const) {
  test(`the newline key before blanks keeps the item's later lines in the new item: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// The editor has no place inside a mark's delimiters, and the edge of marked words is the place
// next to the mark outside it: a caret in an opening delimiter or at the start of the marked words
// stands before the mark, and one in a closing delimiter or at the end of the words after it. So
// the key splits there as between any two words, and before the mark the caret ends past its
// opening delimiters, at the start of the words the new item takes. A mark that goes on past the
// marker line's end closes at the end of the words on that line and opens again where the new
// item's words start, on the next line.
for (const [before, at, after, caret, items] of [
  [
    "- **Bold**",
    3,
    "- \n- **Bold**",
    7,
    [
      [null, []],
      [null, [["Bold", "strong"]]],
    ],
  ],
  [
    "- **Bold**",
    8,
    "- **Bold**\n- ",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, []],
    ],
  ],
  [
    "- **Bold**",
    9,
    "- **Bold**\n- ",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, []],
    ],
  ],
  [
    "- **Bold\n  text**",
    8,
    "- **Bold**\n- \n  **text**",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
    ],
  ],
  [
    "- [ref text][r]\n\n[r]: https://example.com",
    3,
    "- \n- [ref text][r]\n\n[r]: https://example.com",
    6,
    [
      [null, []],
      [null, [["ref text", "linkReference"]]],
    ],
  ],
  [
    "- [ref text][r]\n\n[r]: https://example.com",
    13,
    "- [ref text][r]\n- \n\n[r]: https://example.com",
    18,
    [
      [null, [["ref text", "linkReference"]]],
      [null, []],
    ],
  ],
] as const) {
  test(`the newline key at the edge of markup splits outside it: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(itemRuns(after)).toEqual(items);
  });
}

// The editor has no place inside a picture, an inline HTML tag, an escape or a character
// reference, which it holds as the one character it stands for, and splits an autolink, a bare
// web address, or a collapsed or shortcut reference link, whose words are its label, into links
// it writes anew; the box keeps each of them whole, as one unit, and does not split a code span
// where a backtick or a space at the edge of a part would change its code, nor one the marker
// line ends inside, where the editor keeps the line break in the code. A caret inside any of them
// stands at its nearer edge, before it where both are as near, as in an escape, and before a unit
// that goes on past the marker line; the key splits there as the editor's Enter does at that
// edge. After an autolink, a bare web address, or a collapsed or shortcut reference link at the
// start of the new item's words the words typed there stay outside the link, where the editor's
// join it: typed into a reference's words they would change its label. The editor keeps no mark
// on a picture, so its typing before a picture inside marks takes none; the box's typing there,
// after the marks opened again, takes them, since words typed before the delimiters would leave
// GFM no mark around the picture and the words after it.
for (const [before, at, after, caret, items, typed] of [
  [
    "- ![alt text](https://example.com/a.png)",
    7,
    "- \n- ![alt text](https://example.com/a.png)",
    5,
    [
      [null, []],
      [null, [["alt text", "image https://example.com/a.png"]]],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["alt text", "image https://example.com/a.png"],
        ],
      ],
    ],
  ],
  [
    "- a ![alt](https://example.com/a.png) c",
    36,
    "- a ![alt](https://example.com/a.png)\n-  c",
    40,
    [
      [
        null,
        [
          ["a ", ""],
          ["alt", "image https://example.com/a.png"],
        ],
      ],
      [null, [["c", ""]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["alt", "image https://example.com/a.png"],
        ],
      ],
      [null, [["Zed c", ""]]],
    ],
  ],
  [
    "- a <b>bold</b> c",
    6,
    "- a <b>\n- bold</b> c",
    10,
    [
      [
        null,
        [
          ["a ", ""],
          ["<b>", "html"],
        ],
      ],
      [
        null,
        [
          ["bold", ""],
          ["</b>", "html"],
          [" c", ""],
        ],
      ],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["<b>", "html"],
        ],
      ],
      [
        null,
        [
          ["Zedbold", ""],
          ["</b>", "html"],
          [" c", ""],
        ],
      ],
    ],
  ],
  [
    "- a <b>bold</b> c",
    13,
    "- a <b>bold\n- </b> c",
    14,
    [
      [
        null,
        [
          ["a ", ""],
          ["<b>", "html"],
          ["bold", ""],
        ],
      ],
      [
        null,
        [
          ["</b>", "html"],
          [" c", ""],
        ],
      ],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["<b>", "html"],
          ["bold", ""],
        ],
      ],
      [
        null,
        [
          ["Zed", ""],
          ["</b>", "html"],
          [" c", ""],
        ],
      ],
    ],
  ],
  [
    "- <https://example.com>",
    12,
    "- \n- <https://example.com>",
    5,
    [
      [null, []],
      [null, [["https://example.com", "link https://example.com"]]],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["https://example.com", "link https://example.com"],
        ],
      ],
    ],
  ],
  [
    "- a <https://example.com> c",
    22,
    "- a <https://example.com>\n-  c",
    28,
    [
      [
        null,
        [
          ["a ", ""],
          ["https://example.com", "link https://example.com"],
        ],
      ],
      [null, [["c", ""]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["https://example.com", "link https://example.com"],
        ],
      ],
      [null, [["Zed c", ""]]],
    ],
  ],
  [
    "- a https://example.com c",
    7,
    "- a \n- https://example.com c",
    7,
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["https://example.com", "link https://example.com"],
          [" c", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [null, [["Zedhttps://example.com c", ""]]],
    ],
  ],
  [
    "- a www.example.com c",
    17,
    "- a www.example.com\n-  c",
    22,
    [
      [
        null,
        [
          ["a ", ""],
          ["www.example.com", "link http://www.example.com"],
        ],
      ],
      [null, [["c", ""]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["www.example.com", "link http://www.example.com"],
        ],
      ],
      [null, [["Zed c", ""]]],
    ],
  ],
  [
    "- a [link][] c\n\n[link]: https://example.com",
    10,
    "- a [link][]\n-  c\n\n[link]: https://example.com",
    15,
    [
      [
        null,
        [
          ["a ", ""],
          ["link", "linkReference"],
        ],
      ],
      [null, [["c", ""]]],
    ],
    [
      [
        null,
        [
          ["a ", ""],
          ["link", "linkReference"],
        ],
      ],
      [null, [["Zed c", ""]]],
    ],
  ],
  [
    "- a [link] c\n\n[link]: https://example.com",
    6,
    "- a \n- [link] c\n\n[link]: https://example.com",
    7,
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["link", "linkReference"],
          [" c", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["link", "linkReference"],
          [" c", ""],
        ],
      ],
    ],
  ],
  [
    "- a \\*b c",
    5,
    "- a \n- \\*b c",
    7,
    [
      [null, [["a", ""]]],
      [null, [["*b c", ""]]],
    ],
    [
      [null, [["a", ""]]],
      [null, [["Zed*b c", ""]]],
    ],
  ],
  [
    "- ``a`b``",
    6,
    "- ``a`b``\n- ",
    12,
    [
      [null, [["a`b", "inlineCode"]]],
      [null, []],
    ],
    [
      [null, [["a`b", "inlineCode"]]],
      [null, [["Zed", ""]]],
    ],
  ],
  [
    "- a ``x`y`` c",
    7,
    "- a \n- ``x`y`` c",
    7,
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["x`y", "inlineCode"],
          [" c", ""],
        ],
      ],
    ],
    [
      [null, [["a", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["x`y", "inlineCode"],
          [" c", ""],
        ],
      ],
    ],
  ],
  [
    "- `code\n  text`",
    7,
    "- \n- `code\n  text`",
    5,
    [
      [null, []],
      [null, [["code\ntext", "inlineCode"]]],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["code\ntext", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- **a ![p](u) b**",
    8,
    "- **a** \n- **![p](u) b**",
    13,
    [
      [null, [["a", "strong"]]],
      [
        null,
        [
          ["p", "image u+strong"],
          [" b", "strong"],
        ],
      ],
    ],
    [
      [null, [["a", "strong"]]],
      [
        null,
        [
          ["Zed", "strong"],
          ["p", "image u+strong"],
          [" b", "strong"],
        ],
      ],
    ],
  ],
  [
    "- [ref text][]\n\n[ref text]: https://example.com",
    4,
    "- \n- [ref text][]\n\n[ref text]: https://example.com",
    5,
    [
      [null, []],
      [null, [["ref text", "linkReference"]]],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["ref text", "linkReference"],
        ],
      ],
    ],
  ],
  [
    "- [ref text]\n\n[ref text]: https://example.com",
    4,
    "- \n- [ref text]\n\n[ref text]: https://example.com",
    5,
    [
      [null, []],
      [null, [["ref text", "linkReference"]]],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["ref text", "linkReference"],
        ],
      ],
    ],
  ],
  [
    "- x &amp; z",
    8,
    "- x &amp;\n-  z",
    12,
    [
      [null, [["x &", ""]]],
      [null, [["z", ""]]],
    ],
    [
      [null, [["x &", ""]]],
      [null, [["Zed z", ""]]],
    ],
  ],
  [
    "- x &amp; z",
    6,
    "- x \n- &amp; z",
    7,
    [
      [null, [["x", ""]]],
      [null, [["& z", ""]]],
    ],
    [
      [null, [["x", ""]]],
      [null, [["Zed& z", ""]]],
    ],
  ],
  [
    "- x &#123; z",
    7,
    "- x \n- &#123; z",
    7,
    [
      [null, [["x", ""]]],
      [null, [["{ z", ""]]],
    ],
    [
      [null, [["x", ""]]],
      [null, [["Zed{ z", ""]]],
    ],
  ],
  [
    "- x &#x7B; z",
    8,
    "- x &#x7B;\n-  z",
    13,
    [
      [null, [["x {", ""]]],
      [null, [["z", ""]]],
    ],
    [
      [null, [["x {", ""]]],
      [null, [["Zed z", ""]]],
    ],
  ],
] as const) {
  test(`the newline key inside a unit of the words splits at its nearer edge: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(itemRuns(after)).toEqual(items);
    expect(itemRuns(typeZed(after, caret))).toEqual(typed);
  });
}

// A name HTML does not know makes no character reference, so `&foo;` is five characters of the
// words, as the editor holds them, and the newline key splits it where the caret stands.
test("the newline key splits an unknown name after `&` as words", () => {
  expect(pressNewline("- x &foo; z", 7)).toEqual({ caret: 10, text: "- x &fo\n- o; z" });
  expect(itemRuns("- x &fo\n- o; z")).toEqual([
    [null, [["x &fo", ""]]],
    [null, [["o; z", ""]]],
  ]);
});

// At the start of an item's words, the editor's caret takes the marks the words open with, but not
// a code span's: the words typed there join the strong, emphasis, strikethrough, link or full
// reference link the words open with, and stay outside a code span. So where the new item's words
// open with such a mark, the caret ends past its opening delimiters, and before a code span's
// backtick, whether the split is at the start of the item's words or between words.
for (const [before, at, after, caret, items, typed] of [
  [
    "- **Bold** x",
    0,
    "- \n- **Bold** x",
    7,
    [
      [null, []],
      [
        null,
        [
          ["Bold", "strong"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["ZedBold", "strong"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- *em* x",
    2,
    "- \n- *em* x",
    6,
    [
      [null, []],
      [
        null,
        [
          ["em", "emphasis"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zedem", "emphasis"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- ~~del~~ x",
    2,
    "- \n- ~~del~~ x",
    7,
    [
      [null, []],
      [
        null,
        [
          ["del", "delete"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zeddel", "delete"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- [link](https://example.com) x",
    2,
    "- \n- [link](https://example.com) x",
    6,
    [
      [null, []],
      [
        null,
        [
          ["link", "link https://example.com"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zedlink", "link https://example.com"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- `code` x",
    2,
    "- \n- `code` x",
    5,
    [
      [null, []],
      [
        null,
        [
          ["code", "inlineCode"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", ""],
          ["code", "inlineCode"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- **`code`** x",
    0,
    "- \n- **`code`** x",
    7,
    [
      [null, []],
      [
        null,
        [
          ["code", "inlineCode+strong"],
          [" x", ""],
        ],
      ],
    ],
    [
      [null, []],
      [
        null,
        [
          ["Zed", "strong"],
          ["code", "inlineCode+strong"],
          [" x", ""],
        ],
      ],
    ],
  ],
  [
    "- [x] **Bold**",
    0,
    "- [ ] \n- [x] **Bold**",
    15,
    [
      [null, [["[ ]", ""]]],
      [true, [["Bold", "strong"]]],
    ],
    [
      [null, [["[ ]", ""]]],
      [true, [["ZedBold", "strong"]]],
    ],
  ],
  [
    "- a **b**",
    4,
    "- a \n- **b**",
    9,
    [
      [null, [["a", ""]]],
      [null, [["b", "strong"]]],
    ],
    [
      [null, [["a", ""]]],
      [null, [["Zedb", "strong"]]],
    ],
  ],
  [
    "- [ref text][r]\n\n[r]: https://example.com",
    0,
    "- \n- [ref text][r]\n\n[r]: https://example.com",
    6,
    [
      [null, []],
      [null, [["ref text", "linkReference"]]],
    ],
    [
      [null, []],
      [null, [["Zedref text", "linkReference"]]],
    ],
  ],
  [
    "- a [ref text][r]\n\n[r]: https://example.com",
    4,
    "- a \n- [ref text][r]\n\n[r]: https://example.com",
    8,
    [
      [null, [["a", ""]]],
      [null, [["ref text", "linkReference"]]],
    ],
    [
      [null, [["a", ""]]],
      [null, [["Zedref text", "linkReference"]]],
    ],
  ],
] as const) {
  test(`the newline key leaves the caret past the opening delimiters of the new item's words: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(itemRuns(after)).toEqual(items);
    expect(itemRuns(typeZed(after, caret))).toEqual(typed);
  });
}

// A number wider than the item's moves the new item's content column right by the width it gains,
// so the item's later lines at or past its content column move as far and stay in the new item,
// as they do when the editor's Enter splits the item there. A line the item reads lazily, less
// indented, and a blank line stay where they are. The caret ends after the new item's marker.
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
] as const) {
  test(`the newline key keeps a wider number's later lines in its item: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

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
// at the same place. A wider number still moves the content right, and a task's new item still
// gets an empty box. An item that ends at the blank line, and one that goes on before it, get the
// new marker line right after their own line. The caret ends after the new item's marker.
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
    "- [ ] One\n\n- [ ] \n  More\n- [ ] Two",
    17,
    [
      ["One", null, 1, false],
      ["More", null, 1, false],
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
  [
    "- One\n\n      - \n- Two",
    "- One\n\n- \n      - \n- Two",
    9,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Two", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key puts the new item's marker line after the blank lines its item goes on after: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

// Where the content an item goes on with after blank lines is a sublist whose first item cannot
// interrupt a paragraph, an empty item or one numbered other than 1, a new marker line with no
// words before the blank lines ends at them, as an empty item that a blank line follows does, and
// one after them would read that first item as more of the words typed on it. So the newline key
// at the end of the item's words puts the new marker on the item's next line with that first
// item's marker after it, in place of the blank lines, right after the new marker and the item's
// own padding, at the new item's content column, as the document service writes the editor's new
// item, an empty paragraph and the sublist, with the sublist on the marker's line. The sublist's
// other lines move as far as its first marker, so an item of the sublist keeps its own sublist,
// and a sublist that stood five columns or more past the new marker comes to its content column
// rather than reading as code. Each later item of the sublist goes to that column too, as
// Shift+Tab moves the items it adopts, wherever it was written, further left or right of the
// first, so it stays in the sublist. Right after the key GFM reads the new item holding the
// sublist (`items`). The caret ends before the inner marker, at the start of the new item's
// words, and once `More` is typed there (`listTypingEdit`) More holds the sublist (`typed`). A
// task's new item is the next table's.
for (const [before, after, caret, items, typed] of [
  [
    "- Alpha\n- Zed\n\n  - \n- Charlie",
    "- Alpha\n- Zed\n- - \n- Charlie",
    16,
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
    "- Alpha\n- Zed\n- 2. Kid\n- Charlie",
    16,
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
    "> - Zed\n> - - \n> - Charlie",
    12,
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
    "9. Zed\n10. 2. Kid\n10. Charlie",
    11,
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
    "- Alpha\n- \n- Zed\n- - \n- Charlie",
    19,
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
    "1. Alpha\n2. \n3. Zed\n4. 1. \n4. Charlie",
    23,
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
    "> - Alpha\n> - \n> - Zed\n> - - \n> - Charlie",
    27,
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
    "-  Zed\n-  - \n- Charlie",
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
    "-  Zed\n-  2. Kid\n      - Deep\n- Charlie",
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
    "> -  Zed\n> -  2. Kid\n>       - Deep\n> - Charlie",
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
    "9.   Zed\n\n        2. Kid\n           - Deep\n10. Charlie",
    "9.   Zed\n10.   2. Kid\n         - Deep\n10. Charlie",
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
    "- Zed\n\n    2. Kid\n   3. Next\n- Charlie",
    "- Zed\n- 2. Kid\n  3. Next\n- Charlie",
    8,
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
    "9. Zed\n10. 2. Kid\n    3. Next\n10. Charlie",
    11,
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
    "-  Zed\n-  2. Kid\n   3. Next\n- Charlie",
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
] as const) {
  test(`the newline key puts the first marker of a sublist after blank lines on the new item's line, when that item cannot interrupt a paragraph: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("Zed") + 3)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(listTypingEdit(after, caret, "More")).toBeDefined();
    expect(gfmItems(typeMore(after, caret))).toEqual(typed);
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
  ["- Zed\n\n  - \n\n  Para\n- Charlie", "- Zed\n- - \n\n  Para\n- Charlie", 8, ""],
  ["- Zed\n\n    - \n\n  Para\n- Charlie", "- Zed\n- - \n\n  Para\n- Charlie", 8, ""],
  ["-  Zed\n\n      - \n\n   Para\n- Charlie", "-  Zed\n-  - \n\n   Para\n- Charlie", 10, ""],
  [
    "> - Zed\n>\n>     - \n>\n>   Para\n> - Charlie",
    "> - Zed\n> - - \n>\n>   Para\n> - Charlie",
    12,
    "",
  ],
  ["9. Zed\n\n     - \n\n   Para\n10. Charlie", "9. Zed\n10. - \n\n    Para\n10. Charlie", 11, ""],
  [
    "- Zed\n\n    2. Kid\nlazy\n\n  Para\n- Charlie",
    "- Zed\n- 2. Kid\nlazy\n\n  Para\n- Charlie",
    8,
    "Kid\nlazy",
  ],
  [
    "> - Zed\n>\n>     2. Kid\nlazy\n>\n>   Para\n> - Charlie",
    "> - Zed\n> - 2. Kid\nlazy\n>\n>   Para\n> - Charlie",
    12,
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
// the item opens with. CommonMark reads no list there, so the newline key at the end of the
// item's line puts the new marker line right after it, with nothing joined and nothing else
// changed, and the words typed there are the browser's own.
test("the newline key joins no marker that stands in code", () => {
  const before = "- ```\n\n  - \n  ```\n- Charlie";
  const after = "- ```\n- \n\n  - \n  ```\n- Charlie";
  expect(pressNewline(before, 5)).toEqual({ caret: 8, text: after });
  expect(gfmItems(after)).toEqual([
    ["", null, 1, null],
    ["", null, 1, null],
    ["", null, 1, null],
  ]);
  expect(listTypingEdit(after, 8, "More")).toBeUndefined();
  expect(gfmItems(typeMore(after, 8))).toEqual([
    ["", null, 1, null],
    ["More", null, 1, null],
    ["", "More", 2, null],
    ["Charlie", null, 1, null],
  ]);
});

// After a task, the new item gets an empty box, which would make a sublist's marker after it on
// its line words. So there the newline key at the end of the item's words puts the new marker
// line, with its empty box, right after the item's line, and the blank lines stay after it. The
// box gives the new item content, so it goes on past the blank lines and holds the sublist: GFM
// reads a box alone as the item's words, `[ ]`, the empty task the editor holds (`items`). The
// caret ends after the box, where `More` typed is the browser's own typing, and More is a task
// that holds the sublist (`typed`), as the editor's More typed there is.
for (const [before, after, caret, items, typed] of [
  [
    "- [x] Zed\n\n  2. Kid\n- [ ] Charlie",
    "- [x] Zed\n- [ ] \n\n  2. Kid\n- [ ] Charlie",
    16,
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
    "- [ ] Alpha\n- [ ] \n- [ ] Zed\n- [ ] \n\n  - \n- [ ] Charlie",
    35,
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
    "> - [ ] Zed\n> - [ ] \n>\n>   - \n> - [ ] Charlie",
    20,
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
    "9. [x] Zed\n10. [ ] \n\n    - \n10. [ ] Charlie",
    19,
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
    "- Alpha\n  - [x] Zed\n  - [ ] \n\n    1) \n- Charlie",
    28,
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
  test(`the newline key after a task keeps the new item's box before the blank lines and a sublist that cannot interrupt a paragraph: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("Zed") + 3)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(listTypingEdit(after, caret, "More")).toBeUndefined();
    expect(gfmItems(typeMore(after, caret))).toEqual(typed);
  });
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

// Away from a list item's own line the newline key is the browser's: in plain text, in code, on
// an item's later line, on a number that cannot start a list inside a paragraph, and on a bare
// marker under a paragraph.
for (const [text, caret] of [
  ["Plain text", 10],
  ["# Heading", 9],
  ["```md\n- One", 11],
  ["    - One", 9],
  ["- One\n  more", 12],
  ["Before\n2. Two", 13],
  ["Before\n- ", 9],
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

// The newline key makes its whole edit, the later lines it moves included, with one native
// insertText, so one undo takes it back, and then puts the caret at the end of the new item's
// marker line, which the edit reaches past.
test("the newline key's one insertText leaves the caret after the new item's marker", () => {
  const field = document.createElement("textarea");
  field.value = "9. Nine\n   1. Child";
  field.setSelectionRange(7, 7);
  const { commands, restore } = standInExecCommand(field);
  try {
    const event = new KeyboardEvent("keydown", { cancelable: true, key: "Enter", keyCode: 13 });
    expect(textareaListNewline(event, field, "Enter")).toBe(true);
    expect(event.defaultPrevented).toBe(true);
    expect(commands).toEqual([["insertText", "\n10. \n    "]]);
    expect(field.value).toBe("9. Nine\n10. \n    1. Child");
    expect([field.selectionStart, field.selectionEnd]).toEqual([12, 12]);
  } finally {
    restore();
  }
});

// Each other edit of the key is one native command too, insertText, or delete where the edit only
// takes text away, so one undo takes it back, the blank line it puts before a line of markers it
// leaves after a paragraph included. The caret then goes where the edit puts it, which the
// command does not leave it at: at the start of the words a split moves, at the end of a moved
// marker line, and on the line an empty item leaves.
for (const [value, at, command, after, caret] of [
  ["- Alpha\n- Bravo", 12, ["insertText", "\n- "], "- Alpha\n- Br\n- avo", 15],
  ["- Bravo", 0, ["insertText", "\n- "], "- \n- Bravo", 5],
  [
    "- Alpha\n  - - Bravo",
    14,
    ["insertText", "\n  - - \n    - "],
    "- Alpha\n\n  - - \n    - Bravo",
    22,
  ],
  ["- Parent\n  - ", 13, ["insertText", "- "], "- Parent\n- ", 11],
  ["- Alpha\n- \n- Bravo", 10, ["insertText", "\n\n\n"], "- Alpha\n\n\n\n- Bravo", 9],
  ["- ", 2, ["delete", undefined], "", 0],
] as const) {
  test(`the newline key's one command leaves the caret where its edit puts it: ${JSON.stringify(value)} at ${at}`, () => {
    const field = document.createElement("textarea");
    field.value = value;
    field.setSelectionRange(at, at);
    const { commands, restore } = standInExecCommand(field);
    try {
      const event = new KeyboardEvent("keydown", { cancelable: true, key: "Enter", keyCode: 13 });
      expect(textareaListNewline(event, field, "Enter")).toBe(true);
      expect(event.defaultPrevented).toBe(true);
      expect(commands).toEqual([command]);
      expect(field.value).toBe(after);
      expect([field.selectionStart, field.selectionEnd]).toEqual([caret, caret]);
    } finally {
      restore();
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
