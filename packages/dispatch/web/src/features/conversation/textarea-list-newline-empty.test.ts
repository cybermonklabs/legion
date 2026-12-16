/**
 * The newline key on an empty item: at the first level it ends the list, on the last item of a
 * sublist that holds nothing it moves the item out, in the middle of a sublist it leaves a
 * paragraph of the parent, and on a blank marker line of any other item that holds more, a sublist
 * included, it splits the item, at the start of its words where they open on the next line. Where
 * the text it would write reads another block otherwise, or the parent of an empty last item holds
 * blocks after its sublist, it changes nothing.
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
  pressedNewline,
  pressNewline,
  type Run,
  typeMore,
  typeZed,
} from "./textarea-list-fixture";
import { boxBlocks } from "./textarea-list-box-reading";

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

for (const [name, before, at, after, caret, words] of [
  [
    "end",
    "- Alpha\n  - \n    - Bravo\n      - Charlie",
    40,
    "- Alpha\n  - \n    - Bravo\n      - Charlie\n      - ",
    49,
    ["Charlie", ""],
  ],
  [
    "numbered",
    "- Alpha\n  - \n    1. Bravo\n       1. Charlie",
    43,
    "- Alpha\n  - \n    1. Bravo\n       1. Charlie\n       2. ",
    54,
    ["Charlie", ""],
  ],
  [
    "quoted",
    "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie",
    48,
    "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie\n>       - ",
    59,
    ["Charlie", ""],
  ],
  [
    "after a blank",
    "- Alpha\n  - \n    - Bravo\n\n      - Charlie",
    41,
    "- Alpha\n  - \n    - Bravo\n\n      - Charlie\n      - ",
    50,
    ["Charlie", ""],
  ],
  [
    "start",
    "- Alpha\n  - \n    - Bravo\n      - Charlie",
    33,
    "- Alpha\n  - \n    - Bravo\n\n      - \n      - Charlie",
    43,
    ["", "Charlie"],
  ],
] as const) {
  test(`the newline key under a chain-held item preserves the raw sublist: ${name}`, () => {
    const edited = pressNewline(before, at);
    expect(edited).toEqual({ caret, text: after });
    if (edited === undefined) throw new Error("The newline key refused the chain-held item");
    expect(
      gfmItems(edited.text)
        .filter(([, parent]) => parent === "Bravo")
        .map(([word]) => word)
    ).toEqual([...words]);
  });
}

// GFM reads the line of an empty item that a line of markers alone right under Alpha's words
// supplies as the underline of a heading, and the box reads that item holding Bravo's sublist. The
// newline key splits it, as the editor's Enter splits an empty item that holds a sublist: a new
// empty item goes right before it, it keeps the sublist, and a blank line before the two keeps
// Alpha's words a paragraph, so GFM reads the box's items after the key and after `Zed` typed.
for (const [name, before, at, after, caret] of [
  [
    "H-lift-bullet-marker",
    "- Alpha\n  - \n    - Bravo\n      - Charlie",
    10,
    "- Alpha\n\n  - \n  - \n    - Bravo\n      - Charlie",
    18,
  ],
  [
    "H-lift-bullet-end",
    "- Alpha\n  - \n    - Bravo\n      - Charlie",
    12,
    "- Alpha\n\n  - \n  - \n    - Bravo\n      - Charlie",
    18,
  ],
  [
    "H-lift-num-marker",
    "- Alpha\n  - \n    1. Bravo\n       1. Charlie",
    10,
    "- Alpha\n\n  - \n  - \n    1. Bravo\n       1. Charlie",
    18,
  ],
  [
    "H-lift-num-end",
    "- Alpha\n  - \n    1. Bravo\n       1. Charlie",
    12,
    "- Alpha\n\n  - \n  - \n    1. Bravo\n       1. Charlie",
    18,
  ],
  [
    "H-lift-quote-marker",
    "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie",
    14,
    "> - Alpha\n>\n>   - \n>   - \n>     - Bravo\n>       - Charlie",
    25,
  ],
  [
    "H-lift-quote-end",
    "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie",
    16,
    "> - Alpha\n>\n>   - \n>   - \n>     - Bravo\n>       - Charlie",
    25,
  ],
  [
    "H-lift-blank-marker",
    "- Alpha\n  - \n    - Bravo\n\n      - Charlie",
    10,
    "- Alpha\n\n  - \n  - \n    - Bravo\n\n      - Charlie",
    18,
  ],
  [
    "H-lift-blank-end",
    "- Alpha\n  - \n    - Bravo\n\n      - Charlie",
    12,
    "- Alpha\n\n  - \n  - \n    - Bravo\n\n      - Charlie",
    18,
  ],
] as const) {
  test(`${name}: the newline key splits an empty last sub-item that holds a sublist`, () => {
    const edited = pressedNewline(before, at);
    expect(edited).toEqual({ caret, text: after });
    expect(gfmItems(edited.text)).toEqual([
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["Bravo", "", 3, null],
      ["Charlie", "Bravo", 4, null],
    ]);
    const typed = typeZed(edited.text, edited.caret);
    expect(gfmItems(typed)).toEqual([
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["Zed", "Alpha", 2, null],
      ["Bravo", "Zed", 3, null],
      ["Charlie", "Bravo", 4, null],
    ]);
    expect(blockWords(firstItem(gfmTree(typed), (item) => itemWords(item) === "Zed"))).toEqual([
      "Zed",
      "list",
    ]);
  });
}

/** The list items the box reads in `markdown` (`boxBlocks`), each with its own words, its parent
 *  item's words or null for an item in no other item, and how many items hold it with itself
 *  counted, as `gfmItems` reads GFM's: the box reads a line of markers alone under an item's words
 *  as empty items, where GFM reads a heading's underline. */
function boxItems(markdown: string): readonly (readonly [string, string | null, number])[] {
  const items: (readonly [string, string | null, number])[] = [];
  const walk = (nodes: readonly MarkdownNode[], parent: string | null, depth: number) => {
    for (const node of nodes) {
      const words = node.type === "listItem" ? itemWords(node) : undefined;
      const inner = words === undefined ? depth : depth + 1;
      if (words !== undefined) items.push([words, parent, inner]);
      walk(node.children ?? [], words ?? parent, inner);
    }
  };
  walk(boxBlocks(markdown), null, 0);
  return items;
}

// An empty item that holds a sublist splits, as the editor's Enter splits it, also the outer item
// of a line of two markers right under an item's words, which the editor holds as that item once
// its own Tab wrote the line, and where its holder holds blocks after the sublist: a new empty item
// goes right before it, in its list, and it keeps its sublist. The caret ends right after its
// marker, before the inner one, where `More` typed goes into it (`listTypingEdit`). GFM reads the
// items the box reads, after the key and after `More` typed.
for (const [name, before, carets, after, caret, items, typed] of [
  [
    "over a sibling of its inner item",
    "- Alpha\n  - - \n    - Bravo",
    [8, 9, 10, 11, 12],
    "- Alpha\n\n  - \n  - - \n    - Bravo",
    18,
    [
      ["Alpha", null, 1],
      ["", "Alpha", 2],
      ["", "Alpha", 2],
      ["", "", 3],
      ["Bravo", "", 3],
    ],
    [
      ["Alpha", null, 1],
      ["", "Alpha", 2],
      ["More", "Alpha", 2],
      ["", "More", 3],
      ["Bravo", "More", 3],
    ],
  ],
  [
    "over a child of its inner item",
    "- Alpha\n  - - \n      - Bravo",
    [8, 9, 10, 11, 12],
    "- Alpha\n\n  - \n  - - \n      - Bravo",
    18,
    [
      ["Alpha", null, 1],
      ["", "Alpha", 2],
      ["", "Alpha", 2],
      ["", "", 3],
      ["Bravo", "", 4],
    ],
    [
      ["Alpha", null, 1],
      ["", "Alpha", 2],
      ["More", "Alpha", 2],
      ["", "More", 3],
      ["Bravo", "", 4],
    ],
  ],
  [
    "before an item of the first level",
    "- Alpha\n  - - \n- Charlie",
    [12],
    "- Alpha\n\n  - \n  - - \n- Charlie",
    18,
    [
      ["Alpha", null, 1],
      ["", "Alpha", 2],
      ["", "Alpha", 2],
      ["", "", 3],
      ["Charlie", null, 1],
    ],
    [
      ["Alpha", null, 1],
      ["", "Alpha", 2],
      ["More", "Alpha", 2],
      ["", "More", 3],
      ["Charlie", null, 1],
    ],
  ],
  [
    "under words a lazy line ends, before a paragraph of its holder",
    "   - a\n    -\n      - - \n      b\n      - - \n      b\n- Last x",
    [13, 16, 19],
    "   - a\n    -\n\n      - \n      - - \n      b\n\n      - - \n      b\n- Last x",
    31,
    [
      ["a\n-", null, 1],
      ["", "a\n-", 2],
      ["", "a\n-", 2],
      ["", "", 3],
      ["", "a\n-", 2],
      ["", "", 3],
      ["Last x", null, 1],
    ],
    [
      ["a\n-", null, 1],
      ["", "a\n-", 2],
      ["More", "a\n-", 2],
      ["", "More", 3],
      ["", "a\n-", 2],
      ["", "", 3],
      ["Last x", null, 1],
    ],
  ],
] as const) {
  for (const at of carets) {
    test(`the newline key splits the outer empty item of two markers: ${name}, at ${at}`, () => {
      const edited = pressedNewline(before, at);
      expect(edited).toEqual({ caret, text: after });
      expect(boxItems(edited.text)).toEqual(items);
      expect(gfmItems(edited.text).map(([words, parent, depth]) => [words, parent, depth])).toEqual(
        items.map((item) => [...item])
      );
      const more = typeMore(edited.text, edited.caret);
      expect(boxItems(more)).toEqual(typed);
      expect(gfmItems(more).map(([words, parent, depth]) => [words, parent, depth])).toEqual(
        typed.map((item) => [...item])
      );
    });
  }
}

// An ordinary empty item deeper down a chain of supplied ones splits too, as the editor's Enter
// splits it.
test("the newline key splits an ordinary empty item holding descendants below a chain", () => {
  const before = "- Alpha\n  - \n    - \n      - \n        - Bravo\n          - Charlie";
  const after = "- Alpha\n  - \n    - \n      - \n      - \n        - Bravo\n          - Charlie";
  const edited = pressedNewline(before, 28);
  expect(edited).toEqual({ caret: 37, text: after });
  expect(boxItems(edited.text)).toEqual([
    ["Alpha", null, 1],
    ["", "Alpha", 2],
    ["", "", 3],
    ["", "", 4],
    ["", "", 4],
    ["Bravo", "", 5],
    ["Charlie", "Bravo", 6],
  ]);
  const typed = typeZed(edited.text, edited.caret);
  expect(boxItems(typed)).toEqual([
    ["Alpha", null, 1],
    ["", "Alpha", 2],
    ["", "", 3],
    ["", "", 4],
    ["Zed", "", 4],
    ["Bravo", "Zed", 5],
    ["Charlie", "Bravo", 6],
  ]);
  expect(blockWords(firstItem(gfmTree(typed), (item) => itemWords(item) === "Zed"))).toEqual([
    "Zed",
    "list",
  ]);
});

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

for (const [name, before, at, caret, items] of [
  // The task reader assigns the later `[x]` paragraph to Zero too; its pre-key state is checked.
  [
    "reported task boundary",
    "* [ ] Zero\n  * [ ] Alpha\n  *\n  [x]   ```\n    x\n    ```\n*\n* [x] ZedBravo\n",
    55,
    62,
    [
      ["Zero", null, 1, true],
      ["Alpha", "Zero", 2, false],
      ["", "Zero", 2, null],
      ["ZedBravo", null, 1, true],
    ],
  ],
  [
    "backticks",
    "- Zero\n  ```\n-\n- Bravo\n",
    13,
    20,
    [
      ["Zero", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "tildes",
    "- Zero\n  ~~~~lang\n-\n- Bravo\n",
    18,
    26,
    [
      ["Zero", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key closes an open fenced-code boundary before ending the list: ${name}`, () => {
    const result = pressedNewline(before, at);
    expect(result.caret).toBe(caret);
    expect(result.text.slice(0, at)).toBe(before.slice(0, at));
    expect(gfmItems(result.text)).toEqual(items);
    const typed = typeZed(result.text, result.caret);
    expect(gfmItems(typed)).toEqual(items);
    for (const text of [result.text, typed]) {
      const blocks = gfmTree(text).children ?? [];
      const zero = firstItem(blocks[0] as MarkdownNode);
      expect(zero?.children?.find((block) => block.type === "code")?.value).toBe("");
      if (text === result.text) {
        expect(blocks.map((block) => block.type)).toEqual(["list"]);
      } else {
        expect(blocks.map((block) => block.type)).toEqual(["list", "paragraph", "list"]);
        expect(blocks[1]?.children?.[0]?.value).toBe("Zed");
      }
    }
  });
}

// Where the empty item opens a quote right after a list, its quote's first line, the key ends the
// quote's list as above, a task's box and all: the quoted blank line it puts before that line
// opens the same quote, which keeps the line and stays after the list. So it is in quotes nested
// on the line and before a later item of the quote's list. The caret stays on the emptied line,
// where `Zed` typed is the words of the innermost quote (`quoted`), and GFM reads the same items
// after the key and after the typing.
for (const [before, at, after, caret, items, quoted] of [
  ["- Alpha\n> - ", 12, "- Alpha\n>\n> ", 12, [["Alpha", null, 1, null]], ["Zed"]],
  ["- Alpha\n> > - ", 14, "- Alpha\n> >\n> > ", 16, [["Alpha", null, 1, null]], ["Zed"]],
  ["- Alpha\n> - [ ] ", 16, "- Alpha\n>\n> ", 12, [["Alpha", null, 1, null]], ["Zed"]],
  [
    "- Alpha\n> - \n> - Bravo",
    12,
    "- Alpha\n>\n> \n>\n> - Bravo",
    12,
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["Zed", "list"],
  ],
] as const) {
  test(`the newline key on an empty item that opens a quote keeps the quote: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    const zed = typeZed(after, caret);
    expect(gfmItems(zed)).toEqual(items);
    let quote = gfmTree(zed).children?.find((block) => block.type === "blockquote");
    while (quote?.children?.[0]?.type === "blockquote") quote = quote.children[0];
    const words: readonly string[] = blockWords(quote);
    expect(words).toEqual(quoted);
  });
}

// On an empty last item of a sublist, the newline key moves the item out one level, wherever the
// caret stands on the line, as Shift+Tab moves it and as the editor's Enter does: it becomes the
// next item of its parent's list, with the number Shift+Tab gives it. A bare marker gets the
// space after it that typing into the item needs. An empty task stays a task, with an unchecked
// box, as the editor leaves it, and a box with no space after it gets one, so the words typed
// there are the task's. A new empty item that Tab nested under its parent's words is a list item
// too, though CommonMark reads it as more of those words, whichever marker that line holds, as `+`
// under a `-` item, and an empty item under it stands in it and moves out of it beside it, though
// GFM reads a line of one `-` there as the underline of the words above. The caret ends at the end
// of the moved marker line, so the words typed next go into the moved item.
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
  [
    "- Alpha\n  +\n- Charlie",
    11,
    "- Alpha\n+ \n- Charlie",
    10,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  -\n    - ",
    18,
    "- Alpha\n\n  -\n  - ",
    17,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "Alpha", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["Zed", "Alpha", 2, null],
    ],
  ],
] as const) {
  test(`the newline key moves an empty last item of a sublist out: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// A split whose direct holder is a difference-(2) empty item must keep that holder in Dispatch's
// reading too. The blank goes before the chain, not before the split marker's line.
for (const [before, at, after, caret, items] of [
  [
    "- Alpha\n  - \n    - Bravo",
    19,
    "- Alpha\n\n  - \n    - \n    - Bravo",
    27,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
    ],
  ],
  [
    "- Alpha\n  - \n    - Bravo",
    24,
    "- Alpha\n\n  - \n    - Bravo\n    - ",
    32,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["Bravo", "", 3, null],
      ["", "", 3, null],
    ],
  ],
] as const) {
  test(`the newline key splits an item under a chain of empty items: ${JSON.stringify(before)} at ${at}`, () => {
    const edited = pressedNewline(before, at);
    expect(edited).toEqual({ caret, text: after });
    expect(gfmItems(edited.text)).toEqual(items);
  });
}

// Where the box holds the item the newline key splits in an empty item of a chain under an item's
// words (difference (2) of R7), as `kid` under `a` and a tab-padded `1.`, or `C` right under `A`'s
// line of a lone `1.`, `*` or `+`, and Dispatch's readers read that chain's line as more of those
// words, the key at the start of the split item's words empties its line and gives the words a
// new item. As written, those readers would read the emptied line as more words or as a heading's
// underline, and a blank line right before it would end the chain's empty item and move both items
// out of it. So the blank line goes before the chain's line, where the box reads one and the
// editor writes one: Dispatch's readers (`items`) and the box then read the chain item with the
// emptied item and the new one in it, and the box keeps each item it read before the key (`kept`)
// at its depth. The caret stands before the words, where words typed join them.
for (const [id, before, at, after, caret, kept, items] of [
  [
    "N-chain-num-10",
    "- a\n  1.\t\n     - kid",
    10,
    "- a\n\n  1.\t\n     - \n     - kid",
    26,
    [
      ["a", null, 1],
      ["", "a", 2],
      ["kid", "", 3],
    ],
    [
      ["a", null, 1, null],
      ["", "a", 2, null],
      ["", "", 3, null],
      ["kid", "", 3, null],
    ],
  ],
  [
    "N-chain-num-16",
    "- a\n  1.\t\n     - kid",
    16,
    "- a\n\n  1.\t\n     - \n     - kid",
    26,
    [
      ["a", null, 1],
      ["", "a", 2],
      ["kid", "", 3],
    ],
    [
      ["a", null, 1, null],
      ["", "a", 2, null],
      ["", "", 3, null],
      ["kid", "", 3, null],
    ],
  ],
  [
    "N-chain-num-17",
    "- a\n  1.\t\n     - kid",
    17,
    "- a\n\n  1.\t\n     - \n     - kid",
    26,
    [
      ["a", null, 1],
      ["", "a", 2],
      ["kid", "", 3],
    ],
    [
      ["a", null, 1, null],
      ["", "a", 2, null],
      ["", "", 3, null],
      ["kid", "", 3, null],
    ],
  ],
  [
    "N2-num-start",
    "1. A\n   1. \n      1. C",
    21,
    "1. A\n\n   1. \n      1. \n      2. C",
    32,
    [
      ["A", null, 1],
      ["", "A", 2],
      ["C", "", 3],
    ],
    [
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["", "", 3, null],
      ["C", "", 3, null],
    ],
  ],
  [
    "N2-star-start",
    "* A\n  * \n    * C",
    15,
    "* A\n\n  * \n    * \n    * C",
    23,
    [
      ["A", null, 1],
      ["", "A", 2],
      ["C", "", 3],
    ],
    [
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["", "", 3, null],
      ["C", "", 3, null],
    ],
  ],
  [
    "N2-plus-start",
    "+ A\n  + \n    + C",
    15,
    "+ A\n\n  + \n    + \n    + C",
    23,
    [
      ["A", null, 1],
      ["", "A", 2],
      ["C", "", 3],
    ],
    [
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["", "", 3, null],
      ["C", "", 3, null],
    ],
  ],
  [
    "N2-star-chain-dash",
    "- A\n  *\n    - C",
    14,
    "- A\n\n  *\n    - \n    - C",
    22,
    [
      ["A", null, 1],
      ["", "A", 2],
      ["C", "", 3],
    ],
    [
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["", "", 3, null],
      ["C", "", 3, null],
    ],
  ],
] as const) {
  test(`${id}: the newline key before words an empty chain item holds puts the blank line before the chain's line`, () => {
    expect(boxItems(before)).toEqual(kept);
    const edited = pressedNewline(before, at);
    expect(edited).toEqual({ caret, text: after });
    expect(gfmItems(edited.text)).toEqual(items);
    const read = gfmItems(edited.text).map(
      ([words, parent, depth]) => [words, parent, depth] as const
    );
    expect(boxItems(edited.text)).toEqual(read);
  });
}

/** The list items GFM reads in `markdown` (`gfmItems`), each as its own words and how many items
 *  hold it with itself counted. */
function itemDepths(markdown: string): readonly (readonly [string, number])[] {
  return gfmItems(markdown).map(([words, , depth]): readonly [string, number] => [words, depth]);
}

// Where the item the newline key splits at the end of its words stands in a difference-(2) empty
// item, a line of markers alone that the box reads as an empty item right under an item's words
// and Dispatch's readers read as words or a heading's underline, or follows one in its holder,
// those readers must read the split item, the new item and that empty item as the box does. So
// the blank line goes before the difference-(2) line, where the editor writes one. `Zed` typed at
// the caret is the new item's words, beside the items kept (`typed`, each item's words and depth).
for (const [id, before, at, after, caret, typed] of [
  [
    "N1-num-end",
    "1. A\n   1. \n   2. C",
    19,
    "1. A\n\n   1. \n   2. C\n   3. ",
    27,
    [
      ["A", 1],
      ["", 2],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "N1-bul-num-end",
    "- A\n  1. \n  2. C",
    16,
    "- A\n\n  1. \n  2. C\n  3. ",
    23,
    [
      ["A", 1],
      ["", 2],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "N1-star-num-end",
    "- A\n  *\n  2. C",
    14,
    "- A\n\n  *\n  2. C\n  3. ",
    21,
    [
      ["A", 1],
      ["", 2],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "N1-chain-para-end",
    "- A\n  - \n    C",
    14,
    "- A\n\n  - \n    C\n  - ",
    20,
    [
      ["A", 1],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "N1-chain-para-star",
    "- A\n  *\n    C",
    13,
    "- A\n\n  *\n    C\n  * ",
    19,
    [
      ["A", 1],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "N1-num-end-quote",
    "> 1. A\n>    1. \n>    2. C",
    25,
    "> 1. A\n>\n>    1. \n>    2. C\n>    3. ",
    36,
    [
      ["A", 1],
      ["", 2],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "N1-dash-chain-end",
    "- A\n  - -\n    2. C",
    18,
    "- A\n\n  - -\n    2. C\n    3. ",
    27,
    [
      ["A", 1],
      ["", 2],
      ["", 3],
      ["C", 3],
      ["Zed", 3],
    ],
  ],
] as const) {
  test(`${id}: the newline key at the end of words its readers hold in another item writes an item they read`, () => {
    const edited = pressedNewline(before, at);
    expect(edited).toEqual({ caret, text: after });
    expect(itemDepths(typeZed(edited.text, edited.caret))).toEqual(typed);
  });
}

// At the start of such an item's words, the line the key leaves keeps its marker alone and the new
// item takes the words. Dispatch's readers must read that emptied item, the split item and the
// difference-(2) empty item that holds them or stands right before them as the box does, so the
// blank line goes before the difference-(2) line, and before the emptied marker's line as well
// where only both keep them (`N2-para-sublist`). They then read the box's items (`items`), and the
// words and blocks of the item that holds them stay as they were (`blocks`, those of the item
// whose words are `holder`), with no heading made of words that were a paragraph.
for (const [id, before, at, after, caret, items, holder, blocks] of [
  [
    "N1-bul-num-start",
    "- A\n  1. \n  2. C",
    15,
    "- A\n\n  1. \n  2. \n  3. C",
    22,
    [
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["", "A", 2, null],
      ["C", "A", 2, null],
    ],
    "A",
    ["A", "list"],
  ],
  [
    "N1-dash-chain-start",
    "- A\n  - -\n    2. C",
    17,
    "- A\n\n  - -\n    2. \n    3. C",
    26,
    [
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["", "", 3, null],
      ["", "", 3, null],
      ["C", "", 3, null],
    ],
    "A",
    ["A", "list"],
  ],
  [
    "N2-para-sublist",
    "- A\n  - \n    B\n    - D",
    21,
    "- A\n\n  - \n    B\n\n    - \n    - D",
    30,
    [
      ["A", null, 1, null],
      ["B", "A", 2, null],
      ["", "B", 3, null],
      ["D", "B", 3, null],
    ],
    "B",
    ["B", "list"],
  ],
] as const) {
  test(`${id}: the newline key at the start of words its readers hold in another item leaves two items they read`, () => {
    const edited = pressedNewline(before, at);
    expect(edited).toEqual({ caret, text: after });
    expect(gfmItems(edited.text)).toEqual(items);
    const kept = firstItem(gfmTree(edited.text), (item) => itemWords(item) === holder);
    expect(blockWords(kept)).toEqual([...blocks]);
  });
}

/** `marked`, a text with a `|` in it, with each line in a quote: after `> `, or `>` alone where
 *  the line is blank. */
function quotedLines(marked: string): string {
  return marked
    .split("\n")
    .map((line) => (line === "" ? ">" : `> ${line}`))
    .join("\n");
}

// The same where the box alone reads the item the key splits, or the item before it, under `A` and
// a line of `-`, `*`, `+` or `1.` alone: at the start or the end of the words of a numbered item
// under that line, and at the end of the words that open under it, plain and in a quote, each also
// with CR LF line endings. The blank line goes before the line of markers alone. The written text
// with the caret's place, `|`, is read with LF line endings, so the test holds what the key writes
// and not which line ending each written line takes. `Zed` typed at the caret is the new item's
// words, or joins the split item's (`typed`, each item's words and depth).
for (const [before, after, typed] of [
  [
    "- A\n  -\n    C|",
    "- A\n\n  -\n    C\n  - |",
    [
      ["A", 1],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "- A\n  - \n    C|",
    "- A\n\n  - \n    C\n  - |",
    [
      ["A", 1],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "- A\n  *\n  2. |C",
    "- A\n\n  *\n  2. \n  3. |C",
    [
      ["A", 1],
      ["", 2],
      ["", 2],
      ["ZedC", 2],
    ],
  ],
  [
    "- A\n  *\n  2. C|",
    "- A\n\n  *\n  2. C\n  3. |",
    [
      ["A", 1],
      ["", 2],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "- A\n  *\n    C|",
    "- A\n\n  *\n    C\n  * |",
    [
      ["A", 1],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "- A\n  1.\n    2. |C",
    "- A\n\n  1.\n    2. \n    3. |C",
    [
      ["A", 1],
      ["", 2],
      ["", 2],
      ["ZedC", 2],
    ],
  ],
  [
    "- A\n  1.\n    2. C|",
    "- A\n\n  1.\n    2. C\n    3. |",
    [
      ["A", 1],
      ["", 2],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "- A\n  1.\n  2. |C",
    "- A\n\n  1.\n  2. \n  3. |C",
    [
      ["A", 1],
      ["", 2],
      ["", 2],
      ["ZedC", 2],
    ],
  ],
  [
    "- A\n  1.\n  2. C|",
    "- A\n\n  1.\n  2. C\n  3. |",
    [
      ["A", 1],
      ["", 2],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "+ A\n  +\n  2. |C",
    "+ A\n\n  +\n  2. \n  3. |C",
    [
      ["A", 1],
      ["", 2],
      ["", 2],
      ["ZedC", 2],
    ],
  ],
  [
    "+ A\n  +\n  2. C|",
    "+ A\n\n  +\n  2. C\n  3. |",
    [
      ["A", 1],
      ["", 2],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
  [
    "+ A\n  +\n    C|",
    "+ A\n\n  +\n    C\n  + |",
    [
      ["A", 1],
      ["C", 2],
      ["Zed", 2],
    ],
  ],
] as const) {
  for (const quoted of [false, true]) {
    for (const crlf of [false, true]) {
      const form = `${quoted ? "in a quote" : "plain"}${crlf ? " with CR LF" : ""}`;
      test(`the newline key writes an item its readers read where only the box reads the split item: ${JSON.stringify(before)} ${form}`, () => {
        const lines = quoted ? quotedLines(before) : before;
        const marked = crlf ? lines.replaceAll("\n", "\r\n") : lines;
        const edited = pressedNewline(marked.replace("|", ""), marked.indexOf("|"));
        const written = `${edited.text.slice(0, edited.caret)}|${edited.text.slice(edited.caret)}`;
        const read = written.replaceAll("\r\n", "\n");
        expect(read).toBe(quoted ? quotedLines(after) : after);
        expect(itemDepths(typeZed(read.replace("|", ""), read.indexOf("|")))).toEqual(typed);
      });
    }
  }
}

// Where the parent of an empty last item of a sublist, one that holds nothing, holds blocks after
// that sublist, such as a paragraph, code, a quote, a rule or another list, the newline key
// changes nothing, wherever the caret stands on the line: the editor's Enter lifts the item and
// puts those blocks in a new item after it, whose marker would go on a line of those blocks, and
// the key changes no line but the empty item's own and the blank lines around it. So it is where
// the empty item comes after other items of its sublist, under a task, in a quote, in a numbered
// list, where the empty item's marker follows its parent's on their line and in a sublist deeper
// down. The text and the caret stay, as Tab and Shift+Tab leave them where they move nothing.
for (const [before, carets] of [
  ["- p\n  - \n\n  para", [8]],
  ["- p\n  -\n\n   * c\n\n    para", [7]],
  ["- Alpha\n- Echo\n\n    - \n\n  Para\n- Charlie", [16, 22]],
  ["> - Alpha\n> - Echo\n>\n>     - \n>\n>   Para\n> - Charlie", [29]],
  ["1. Alpha\n2. Echo\n\n   1. \n\n   Para\n3. Charlie", [24]],
  ["- [x] Alpha\n- [x] Echo\n\n    - \n\n  Para\n- [x] Charlie", [30]],
  ["- [ ] Alpha\n- [ ] Echo\n\n    - [ ] \n\n  Para\n- [ ] Charlie", [34]],
  ["- Alpha\n- Echo\n\n    - \n\n  ```\n  code\n  ```\n- Charlie", [22]],
  ["- Alpha\n- Echo\n\n    - \n\n  ---\n- Charlie", [22]],
  ["* Alpha\n* Echo\n\n    * \n\n  ***\n* Charlie", [22]],
  ["- Alpha\n- Echo\n\n    - \n\n  1. Other\n- Charlie", [22]],
  ["- Alpha\n  - Echo\n\n      - \n\n    Para\n  - Charlie\n- Delta", [26]],
  ["1. Alpha\n2. Echo\n\n   - \n\n   Para\n3. Charlie", [23]],
  ["- Alpha\n- Echo\n\n    - \n\n  Para\n\n  More\n- Charlie", [22]],
  ["- [x]Alpha\n- [x]Echo\n\n    - \n\n  Para\n- Charlie", [28]],
  ["- Alpha\n- - \n\n  Para\n- Charlie", [12]],
  ["- Alpha\n- Echo\n\n    1. \n\n  Para\n- Charlie", [23]],
  ["- Alpha\n- [X]\n  Echo\n\n    - \n\n  Para\n- Charlie", [28]],
  ["- Alpha\n- [x]\n  Echo\n\n    - \n\n  Para\n- Charlie", [28]],
  ["- Alpha\n- [X]\n\n    - \n\n  Para\n- Charlie", [21]],
  ["- Alpha\n- Echo\n\n    - \n\n      code\n- Charlie", [22]],
  ["- Alpha\n- Echo\n\n    - \n\n   ```\n    code\n   ```\n- Charlie", [22]],
  ["- Alpha\n- Echo\n\n    - \n\n    ```\n      code\n    ```\n\n  After\n- Charlie", [22]],
  ["- Alpha\n- Echo\n\n    - \n\n   > Quote\n   > more\n\n  After\n- Charlie", [22]],
  ["- Zero\n  - Alpha\n  - \n\n    more\n- Bravo", [17, 20, 21]],
  ["* Zero\n  * Alpha\n  * \n\n    more\n* Bravo", [21]],
  ["+ Zero\n  + Alpha\n  + \n\n    more\n+ Bravo", [21]],
  ["1. Zero\n   1. Alpha\n   2. \n\n      more\n2. Bravo", [20, 24, 26]],
  ["1) Zero\n   1) Alpha\n   2) \n\n      more\n2) Bravo", [26]],
  ["- Zero\n  - Alpha\n  - \n  more\n- Bravo", [21]],
  ["- Zero\n  - Alpha\n  - \n\n  1. one\n- Bravo", [21]],
  ["> - Zero\n>   - Alpha\n>   - \n>\n>     more\n> - Bravo", [27]],
  ["- [x] Zero\n  - [ ] Alpha\n  - [ ] \n\n  more\n- [x] Bravo", [33]],
  ["- Zero\n  - Alpha\n    - Kid\n    - \n\n      more\n- Bravo", [33]],
  ["- Alpha\n- Echo\n\n    - Kid\n    - \n\n  Para\n- Charlie", [32]],
  ["- a\n  - b\n  - \n\n    ```\n    x\n    ```", [14]],
  ["- a\n  - b\n  - \n\n    ~~~\n    x\n    ~~~", [14]],
  ["-   a\n    - b\n    - \n\n      ```\n      x\n      ```", [20]],
  ["- a\n  - b\n  - \n\n    * c\n\n    d", [14]],
  ["- a\n  - b\n  - \n\n    + y\n\n    d", [14]],
  ["-   a\n    - b\n    - \n\n      * c\n\n      d", [20]],
  ["- a\n  - b\n  - \n\n    ```\n  x\n    ```", [14]],
  ["> - a\n>   - b\n>   - \n>\n>     ```\n>   x\n>     ```", [20]],
  ["1. a\n   1. b\n   2. \n\n      ```\n   x\n      ```", [19]],
  ["- a\n  - b\n  - \n\n    * c\n  * d", [14]],
  ["- a\n  - b\n  - \n\n    * c\n  * d\n\n    dd", [14]],
  ["- a\n  - b\n  - \n\n    > q\n  > r", [14]],
  ["- a\n\n  - \n\n    * c\n  * d\n\n    dd", [9]],
  ["- a\n  - b\n  - \n\n    ```\n      ```\n    ```", [14]],
  ["- P\n  - Alpha\n  - \n\n      code", [16, 18]],
  ["- Zero\n  - Alpha\n  - \n\n      code\n- Bravo", [21]],
  ["- Z\n  - P\n    - Alpha\n    - \n\n        code", [26, 28]],
  ["> - P\n>   - Alpha\n>   - \n>\n>       code", [22, 24]],
  ["-   P\n    - a\n    -\n\n    para\n  - Q", [14, 19]],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty last item changes nothing where its parent holds blocks after its list: ${JSON.stringify(before)} at ${at}`, () => {
      expect(pressNewline(before, at)).toEqual({ caret: at, text: before });
    });
  }
}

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

// The newline key on an empty item changes only that item's line and puts blank lines around it:
// it moves no later line to keep its place. Where no form of the text it would write keeps every
// later block where it stood, the one contract changes nothing (`checkedNewline`), wherever the
// caret stands on the line: the text and the caret stay. The list's end at the
// first level, and the marker's removal from an empty item of a sublist with an item after it,
// would leave a later block that the empty item kept apart, as a blank line after its marker line
// ends it, at or past the content column of the item before it, which would take it in: indented
// code, which the editor writes fenced, a paragraph, a list of another kind, and a later item of
// the list written that far in, with a paragraph after the list. The move of an empty last item
// out of a sublist would put it right before a later item of its parent's list written at or past
// its new content column, which it would take in. So it is in bullet and numbered lists, in a
// quote, in a sublist deeper down and where the parent's marker follows another on its line.
for (const [before, carets] of [
  ["- Alpha\n- \n\n      code", [8, 10]],
  ["- Zero\n- \n\n      code\n- Bravo", [9]],
  ["1. Alpha\n2. \n\n       code", [9, 12]],
  ["> - Alpha\n> - \n>\n>       code", [12, 14]],
  ["- Zero\n- \n\n  more\n- Bravo", [7, 8, 9]],
  ["- Zero\n  - Kid\n- \n\n  more\n- Bravo", [15, 16, 17]],
  ["> - Zero\n> - \n>\n>   more\n> - Bravo", [13]],
  ["- a\n-\n\n  +    l\n\n   para", [4, 5]],
  ["- Alpha\n-\n\n  - Bravo\n\n  Para", [8, 9]],
  ["- Alpha\n-\n\n   - Bravo\n\n   Para", [8, 9]],
  ["1. Alpha\n2.\n\n   3. Bravo\n\n   Para", [9, 11]],
  ["> - Alpha\n> -\n>\n>   - Bravo\n>\n>   Para", [10, 12, 13]],
  ["- P\n  - Alpha\n  -\n\n    - Bravo\n\n    Para", [14, 16, 17]],
  ["- P\n  - Alpha\n  -\n\n     - Bravo\n\n     Para", [17]],
  ["1. P\n   1. Alpha\n   2.\n\n      3. Bravo\n\n      Para", [17, 22]],
  ["- Z\n  - P\n    - Alpha\n    -\n\n      - Bravo\n\n      Para", [27]],
  ["> - P\n>   - Alpha\n>   -\n>\n>     - Bravo\n>\n>     Para", [18, 23]],
  ["- - P\n    - Alpha\n    -\n\n      - Bravo\n\n      Para", [18, 23]],
  ["1. 1. P\n      1. Alpha\n      2.\n\n         3. Bravo\n\n         Para", [23, 31]],
  ["> - - P\n>     - Alpha\n>     -\n>\n>       - Bravo\n>\n>       Para", [22, 29]],
  ["-   P\n    - a\n    -\n  - Q", [14, 19]],
  ["> -   P\n>     - a\n>     -\n>   - Q", [18, 25]],
  ["- ```\n- \n\n  - \n  ```\n- Charlie", [6, 7, 8]],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty item changes nothing where the text it would write reads another block otherwise: ${JSON.stringify(before)} at ${at}`, () => {
      expect(pressNewline(before, at)).toEqual({ caret: at, text: before });
    });
  }
}

// The newline key splits an empty item that holds a sublist: a new empty item goes right before it.
// Where the item's holder holds a block after that sublist, the new empty item can take that block
// in or change it, and Dispatch can read the split item otherwise. Where no form keeps every later
// block, the key changes nothing, with the caret before the item's marker or right after it. So it
// is on a line of two markers, in a quote, before a sublist indented with a tab, and where the
// split would leave a later item standing nowhere.
for (const [before, carets] of [
  [`- a\n${"  - - \n    - -\n  b\n".repeat(3)}- end 6e8fa488-7688-4771-8a75-3619e04f53a8`, [6, 8]],
  [
    `- - a\n${"  - - \n    - -\n  b\n".repeat(3)}- end fc883bbc-ce91-4af5-a68f-b83e94f8ac65`,
    [27, 29],
  ],
  [
    `- - a\n${"  - - \n    - -\n  a\n  a\n      -\n".repeat(3)}- end 8ae57144-c018-4a7c-af0e-454ec738a79b`,
    [39, 41],
  ],
  [`- a\n${"  - - \n\t- 1.\n  b\n".repeat(3)}- end af65e8a2-2eae-4122-ab84-57f4761b1f0c`, [6, 8]],
  [
    `> - a\n${">   - - \n>     - -\n>   a\n>   +\n".repeat(3)}- end e560752f-a71a-4990-a968-fc2ba0a9e679`,
    [10, 12],
  ],
  ["   - a\n      - 1.\n    -\n       code\n   1)\n\t- 1.\n   1. a\n  # h", [13, 15]],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty item that holds a sublist changes nothing where no split keeps its holder's later blocks: ${JSON.stringify(before)} at ${at}`, () => {
      expect(pressNewline(before, at)).toEqual({ caret: at, text: before });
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

// At the first level an empty marker line can still hold a list, so removing its marker would
// discard that item's holder. The newline key splits it instead, leaving an empty item above the
// new item that takes its content.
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
