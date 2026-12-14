/**
 * The newline key on a line of several list markers: a line of markers left after a paragraph,
 * the outer and the inner of two markers, a line of three, and a list item in a quote on an item's
 * marker line.
 */

import { expect, test } from "bun:test";

import { gfmItems, gfmTree, itemWords, type TaskNode } from "../../__tests__/markdown-list-items";
import { pressNewline, typeMore, typeZed } from "./textarea-list-fixture";

/** The words of the items of each list GFM reads in `markdown`, list by list, in document order. */
function listWords(markdown: string): readonly (readonly string[])[] {
  const lists: string[][] = [];
  const walk = (node: TaskNode) => {
    if (node.type === "list") lists.push((node.children ?? []).map(itemWords));
    for (const child of node.children ?? []) walk(child);
  };
  walk(gfmTree(markdown));
  return lists;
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
  [
    "q\n-\t1. 2) b",
    5,
    "q\n\n-\t1. \n    2. 2\\) b",
    16,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["2) b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["More2) b", "", 2, null],
    ],
  ],
  [
    "q\n-\t1. 2) b",
    2,
    "q\n\n-\t\n-   1. 2\\) b",
    10,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["2) b", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["More", null, 1, null],
      ["2) b", "More", 2, null],
    ],
  ],
  [
    "  [r]: /u\n- + 2) [x] b\n| a |\n    b",
    10,
    "  [r]: /u\n\n- \n- + 2\\) [x] b\n| a |\n    b",
    16,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["2) [x] b\n| a |\nb", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["More", null, 1, null],
      ["2) [x] b\n| a |\nb", "More", 2, null],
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
  [
    "- - - - * \n        * Bravo\n        * Charlie\n        * Delta",
    9,
    "- - \n    - \n      - \n        * Bravo\n        * Charlie\n        * Delta",
    20,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["Bravo", "", 5, null],
      ["Charlie", "", 5, null],
      ["Delta", "", 5, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["Zed", "", 4, null],
      ["Bravo", "Zed", 5, null],
      ["Charlie", "Zed", 5, null],
      ["Delta", "Zed", 5, null],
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
// items, one in another, and the words in a new item of the innermost list. So it does where the
// three of one bullet follow a marker of another kind or a quote, as `- - -` after `* `, `+ `,
// `1. ` or `- > `, since CommonMark reads the break inside that item or quote. A line that keeps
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
  [
    "* - - - a\n      - b",
    8,
    "* - - * \n      * a\n      * b",
    17,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["a", "", 4, null],
      ["b", "", 4, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["Zeda", "", 4, null],
      ["b", "", 4, null],
    ],
  ],
  [
    "+ * * * a\n      * b",
    8,
    "+ * * - \n      - a\n      - b",
    17,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["a", "", 4, null],
      ["b", "", 4, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["Zeda", "", 4, null],
      ["b", "", 4, null],
    ],
  ],
  [
    "- > - - - a\n  >     - b",
    10,
    "- > - - * \n  >     * a\n  >     * b",
    21,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["a", "", 4, null],
      ["b", "", 4, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["Zeda", "", 4, null],
      ["b", "", 4, null],
    ],
  ],
  [
    "+ - - - Bravo\n      - Charlie",
    8,
    "+ - - * \n      * Bravo\n      * Charlie",
    17,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["Bravo", "", 4, null],
      ["Charlie", "", 4, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["ZedBravo", "", 4, null],
      ["Charlie", "", 4, null],
    ],
  ],
  [
    "1. - - - Bravo\n       - Charlie",
    9,
    "1. - - * \n       * Bravo\n       * Charlie",
    19,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["Bravo", "", 4, null],
      ["Charlie", "", 4, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["ZedBravo", "", 4, null],
      ["Charlie", "", 4, null],
    ],
  ],
] as const) {
  test(`the newline key keeps a line of three markers from reading as a thematic break: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// Where the other bullet would join the innermost list to the list right after it, as `*` would
// join `- Bravo` and `- Charlie` to `* Delta`, every bullet stays: the emptied marker goes on a
// line of its own at the innermost list's column, and so does each marker before it while the
// markers left on the line would still be three of one bullet, so no line reads as a thematic
// break and only the split item's line changes. GFM then reads the empty item, Bravo and Charlie
// in one list and Delta in its own, every byte from Charlie's line on is as it was, and the caret
// stands before Bravo, where `Zed` typed joins Bravo's words.
for (const [before, at, after, caret, lists, typed] of [
  [
    "- - - Bravo\n    - Charlie\n    * Delta",
    6,
    "- - \n    - \n    - Bravo\n    - Charlie\n    * Delta",
    18,
    [[""], [""], ["", "Bravo", "Charlie"], ["Delta"]],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["ZedBravo", "", 3, null],
      ["Charlie", "", 3, null],
      ["Delta", "", 3, null],
    ],
  ],
  [
    "* * * Bravo\n    * Charlie\n    - Delta",
    6,
    "* * \n    * \n    * Bravo\n    * Charlie\n    - Delta",
    18,
    [[""], [""], ["", "Bravo", "Charlie"], ["Delta"]],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["ZedBravo", "", 3, null],
      ["Charlie", "", 3, null],
      ["Delta", "", 3, null],
    ],
  ],
  [
    "- - - - Bravo\n      - Charlie\n      * Delta",
    8,
    "- - \n    - \n      - \n      - Bravo\n      - Charlie\n      * Delta",
    29,
    [[""], [""], [""], ["", "Bravo", "Charlie"], ["Delta"]],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["ZedBravo", "", 4, null],
      ["Charlie", "", 4, null],
      ["Delta", "", 4, null],
    ],
  ],
  [
    "* * * * Bravo\n      * Charlie\n      - Delta",
    8,
    "* * \n    * \n      * \n      * Bravo\n      * Charlie\n      - Delta",
    29,
    [[""], [""], [""], ["", "Bravo", "Charlie"], ["Delta"]],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["", "", 3, null],
      ["", "", 4, null],
      ["ZedBravo", "", 4, null],
      ["Charlie", "", 4, null],
      ["Delta", "", 4, null],
    ],
  ],
] as const) {
  test(`the newline key keeps every bullet where the other would join the next list: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(after.slice(after.indexOf("\n", caret))).toBe(before.slice(before.indexOf("\n")));
    expect(listWords(after)).toEqual(lists);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// A list in a quote that opens an item on its marker line, as in `- a` / `- > - q`, holds the
// line's list item: the outer item has none there, as the editor holds an empty first paragraph
// before the quote. The newline key acts on `q`'s item, as in `> - q`, wherever the caret stands
// on the line: the new item goes on `q`'s list in the quote, on a line of the quote at the outer
// item's content column, as the editor stores `* a\n*\n  > * q\n  > *` for a caret after `q`, and
// a caret before `q`'s words, before the quote too, stands at their start. So it does for the
// innermost item at any depth of quotes and lists on the line: in quotes nested on it, in a quote
// in an item of a quote, and in a quote in an item that follows another's marker. GFM reads the
// editor's items after the key (`items`) and once `Zed` is typed at the caret (`typed`). `|` marks
// the caret, before the key and after it.
for (const [before, after, items, typed] of [
  [
    "- a\n- > - q|",
    "- a\n- > - q\n  > - |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["q", "", 2, null],
      ["", "", 2, null],
    ],
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["q", "", 2, null],
      ["Zed", "", 2, null],
    ],
  ],
  [
    "- a\n- > - |q",
    "- a\n- > - \n  > - |q",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["q", "", 2, null],
    ],
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedq", "", 2, null],
    ],
  ],
  [
    "- a\n- |> - q",
    "- a\n- > - \n  > - |q",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["q", "", 2, null],
    ],
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedq", "", 2, null],
    ],
  ],
  [
    "- a\n- > > - q|",
    "- a\n- > > - q\n  > > - |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["q", "", 2, null],
      ["", "", 2, null],
    ],
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["q", "", 2, null],
      ["Zed", "", 2, null],
    ],
  ],
  [
    "- a\n- > > - |q",
    "- a\n- > > - \n  > > - |q",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["q", "", 2, null],
    ],
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Zedq", "", 2, null],
    ],
  ],
  [
    "- a\n- > - > - q|",
    "- a\n- > - > - q\n  >   > - |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["q", "", 3, null],
      ["", "", 3, null],
    ],
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["q", "", 3, null],
      ["Zed", "", 3, null],
    ],
  ],
  [
    "- a\n- - > - q|",
    "- a\n- - > - q\n    > - |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["q", "", 3, null],
      ["", "", 3, null],
    ],
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["q", "", 3, null],
      ["Zed", "", 3, null],
    ],
  ],
] as const) {
  test(`the newline key on a list item in a quote on an item's marker line acts on that item: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(items);
    expect(gfmItems(typeZed(text, caret))).toEqual(typed);
  });
}
