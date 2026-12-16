/**
 * The newline key beside a chain of empty items, a line of markers alone that the box reads as
 * empty items right under an item's words, where Dispatch's readers read words or a heading's
 * underline: the key splits an empty item that holds a sublist, and writes each item it names so
 * that both readings read it.
 */

import { expect, test } from "bun:test";

import {
  blockWords,
  firstItem,
  gfmItems,
  gfmTree,
  itemWords,
  listItems,
} from "../../__tests__/markdown-list-items";
import { boxBlocks } from "./textarea-list-box-reading";
import { pressedNewline, pressNewline, typeMore, typeZed } from "./textarea-list-fixture";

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
  return listItems({ children: boxBlocks(markdown), type: "root" }).map(
    ([words, parent, depth]) => [words, parent, depth] as const
  );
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

// A split whose direct holder is an empty item of a chain, a line of markers alone right under an
// item's words, must keep that holder in Dispatch's reading too. The blank goes before the chain,
// not before the split marker's line.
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
// words, as `kid` under `a` and a tab-padded `1.`, or `C` right under `A`'s line of a lone `1.`,
// `*` or `+`, and Dispatch's readers read that chain's line as more of those words, the key at the
// start of the split item's words empties its line and gives the words a new item. As written,
// those readers would read the emptied line as more words or as a heading's underline, and a blank
// line right before it would end the chain's empty item and move both items out of it. So the
// blank line goes before the chain's line, where the box reads one and the editor writes one:
// Dispatch's readers (`items`) and the box then read the chain item with the emptied item and the
// new one in it, and the box keeps each item it read before the key (`kept`) at its depth. The
// caret stands before the words, where words typed join them.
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

// Where the item the newline key splits at the end of its words stands in an empty item of a chain,
// a line of markers alone that the box reads as an empty item right under an item's words and
// Dispatch's readers read as words or a heading's underline, or follows one in its holder, those
// readers must read the split item, the new item and that empty item as the box does. So the blank
// line goes before the chain's line, where the editor writes one. `Zed` typed at the caret is the
// new item's words, beside the items kept (`typed`, each item's words and depth).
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
// chain's empty item that holds them or stands right before them as the box does, so the blank
// line goes before the chain's line, and before the emptied marker's line as well where only both
// keep them (`N2-para-sublist`). They then read the box's items (`items`), and the words and
// blocks of the item that holds them stay as they were (`blocks`, those of the item whose words are
// `holder`), with no heading made of words that were a paragraph.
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
