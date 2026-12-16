/**
 * Shift+Tab's lift, at a caret and over a selection: the later siblings a lifted item adopts, the
 * inner item of a line of two markers and of three, and the parent's later blocks it takes in.
 */

import { expect, test } from "bun:test";

import {
  blockWords,
  commonMarkTree,
  firstItem,
  type GfmItem,
  gfmItems,
  gfmTree,
  itemWords,
  type MarkdownItems,
  markdownItems,
  paragraphWords,
} from "../../__tests__/markdown-list-items";
import { applyEdit } from "./textarea-list-fixture";
import { readsBack } from "./textarea-list-readback";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";
import { listTypingEdit } from "./textarea-list-typing";

for (const [id, before, caret, after, placed] of [
  ["L-empty", "- z\n  - a\n  -", 9, "- z\n- a\n  -", 7],
  ["L-empty-quote", "- z\n  - a\n  -\n    > q", 9, "- z\n- a\n  -\n    > q", 7],
  ["L-two-2", "- z\n  - a\n  - 2. x", 9, "- z\n  - a\n  - 2. x", 9],
  ["L-chain-lift", "- z\n  - - a\n  - b", 11, "- z\n  -\n  - a\n  - b", 13],
  ["L-chain-lift-lazy", "- y\n  z\n  - - a", 15, "- y\n  z\n  -\n  - a", 17],
  // An empty item that holds a block on later lines goes under the lifted item's words, where
  // Dispatch reads its marker as those words and puts the block it holds in the lifted item.
  [
    "L-empty-held-quote",
    "- Zero\n  - Alpha\n  - \n    > q\n- Bravo",
    12,
    "- Zero\n- Alpha\n  - \n    > q\n- Bravo",
    10,
  ],
  [
    "L-empty-held-heading",
    "- Zero\n  - Alpha\n  - \n    # H\n- Bravo",
    12,
    "- Zero\n- Alpha\n  - \n    # H\n- Bravo",
    10,
  ],
  [
    "L-empty-held-fence",
    "- Zero\n  - Alpha\n  - \n    ```\n    x\n    ```\n- Bravo",
    12,
    "- Zero\n- Alpha\n  - \n    ```\n    x\n    ```\n- Bravo",
    10,
  ],
] as const) {
  test(`${id}: Shift+Tab applies the plain lift or refuses it without inserting a blank line`, () => {
    const edit = listTabEdit(before, caret, true);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(placed);
  });
}

for (const [before, caret, after, placed] of [
  ["- z\n  - a\n  -\tb\n    -\tc", 9, "- z\n- a\n  -\tb\n    -\tc", 7],
  ["> - z\n>   - a\n>   -\tb\n>       -\tc", 13, "> - z\n> - a\n>   -\tb\n>       -\tc", 11],
] as const) {
  test(`Shift+Tab keeps an adopted line at its unchanged column byte-for-byte: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, true);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(placed);
  });
}

// Shift+Tab adopts the lifted item's later siblings and adds no blank line. A first adopted line of
// bare markers right under the lifted item's words is an empty item to the box (`emptyItemChain`),
// so it moves, although GFM reads those markers as a setext underline or more of the words
// (`items`). An adopted `- 2. x` would lose its sublist there, so the read-back refuses the key and
// nothing changes. A task's box is words to CommonMark, as is a marker that can interrupt a
// paragraph, and an existing blank or a sublist already keeps the item separate. Both paths keep
// the same words selected and map offsets.
for (const [before, after, items] of [
  [
    "- Parent\n  - First\n  - \n  - Tail",
    "- Parent\n- First\n  - \n  - Tail",
    [
      ["Parent", null],
      ["", null],
      ["Tail", ""],
    ],
  ],
  [
    "1. Parent\n   1. First\n   2. \n   3. Tail",
    "1. Parent\n2. First\n   1. \n   1. Tail",
    [
      ["Parent", null],
      ["First\n1.", null],
      ["Tail", "First\n1."],
    ],
  ],
  [
    "- Parent\n  - First\n  - [ ] \n  - Tail",
    "- Parent\n- First\n  - [ ] \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["[ ]", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "> - Parent\n>   - First\n>   - \n>   - Tail",
    "> - Parent\n> - First\n>   - \n>   - Tail",
    [
      ["Parent", null],
      ["", null],
      ["Tail", ""],
    ],
  ],
  [
    "- Parent\n  - First\n    - Own\n  - \n  - Tail",
    "- Parent\n- First\n  - Own\n  - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["Own", "First"],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  -\n  - Tail",
    "- Parent\n- First\n  -\n  - Tail",
    [
      ["Parent", null],
      ["", null],
      ["Tail", ""],
    ],
  ],
  [
    "- Parent\n  - First\n\n  - \n  - Tail",
    "- Parent\n- First\n\n  - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  - - \n  - Tail",
    "- Parent\n- First\n  - - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["-", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "> - Parent\n>   - First\n>   - - \n>   - Tail",
    "> - Parent\n> - First\n>   - - \n>   - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["-", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  - - [ ] \n  - Tail",
    "- Parent\n- First\n  - - [ ] \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["[ ]", ""],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  - 2. x\n  - Tail",
    "- Parent\n  - First\n  - 2. x\n  - Tail",
    [
      ["Parent", null],
      ["First", "Parent"],
      ["", "Parent"],
      ["x", ""],
      ["Tail", "Parent"],
    ],
  ],
  [
    "- Parent\n  - First\n  - 1. x\n  - Tail",
    "- Parent\n- First\n  - 1. x\n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["x", ""],
      ["Tail", "First"],
    ],
  ],
] satisfies readonly (readonly [string, string, MarkdownItems])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab keeps an adopted empty item: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf("First");
      const to = from + "First".length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from + 3, true)
          : listSelectionTabEdit(before, from, to, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(markdownItems(moved)).toEqual(items);
      expect(moved.slice(edit.map(from), edit.map(to))).toBe("First");
      expect(edit.map(from + 3)).toBe(moved.indexOf("First") + 3);
      expect(edit.map(before.indexOf("Tail"))).toBe(moved.indexOf("Tail"));
    });
  }
}

// Shift+Tab on the inner item of a line of two markers, Bravo in `  - - Bravo`, lifts Bravo beside
// the outer item, whose line keeps its marker alone, and adds no blank line. Right after an item's
// words, the box reads that bare marker as an empty item (`emptyItemChain`), where GFM reads it as
// a setext underline or more of the words (`items`). After a paragraph outside any item the box has
// no such reading, so the read-back refuses the lift and nothing changes. A caret at the start of
// Bravo's words and a selection of them lift Bravo alike, and keep the same place and words.
for (const [before, after, items] of [
  [
    "- Alpha\n  - - Bravo\n  - Charlie\n- Delta",
    "- Alpha\n  -\n  - Bravo\n  - Charlie\n- Delta",
    [
      ["", null, 1, null],
      ["Bravo", "", 2, null],
      ["Charlie", "", 2, null],
      ["Delta", null, 1, null],
    ],
  ],
  [
    "1. Alpha\n   1. 1. Bravo\n   2. Charlie",
    "1. Alpha\n   1.\n   1. Bravo\n   2. Charlie",
    [
      ["Alpha\n1.", null, 1, null],
      ["Bravo", "Alpha\n1.", 2, null],
      ["Charlie", "Alpha\n1.", 2, null],
    ],
  ],
  [
    "- [ ] Alpha\n  - - [ ] Bravo\n  - [ ] Charlie\n- [ ] Delta",
    "- [ ] Alpha\n  -\n  - [ ] Bravo\n  - [ ] Charlie\n- [ ] Delta",
    [
      ["", null, 1, null],
      ["Bravo", "", 2, false],
      ["Charlie", "", 2, false],
      ["Delta", null, 1, false],
    ],
  ],
  [
    "> - Alpha\n>   - - Bravo\n>   - Charlie\n> - Delta",
    "> - Alpha\n>   -\n>   - Bravo\n>   - Charlie\n> - Delta",
    [
      ["", null, 1, null],
      ["Bravo", "", 2, null],
      ["Charlie", "", 2, null],
      ["Delta", null, 1, null],
    ],
  ],
  [
    "Para\n- - Bravo",
    "Para\n- - Bravo",
    [
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ],
  ],
  [
    "- Alpha\n- - Bravo\n- Charlie",
    "- Alpha\n-\n- Bravo\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  - Zulu\n  - - Bravo",
    "- Alpha\n  - Zulu\n  -\n  - Bravo",
    [
      ["Alpha", null, 1, null],
      ["Zulu", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["Bravo", "Alpha", 2, null],
    ],
  ],
] satisfies readonly (readonly [string, string, readonly GfmItem[]])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab on the inner item of a line of two markers keeps the emptied outer item: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf("Bravo");
      const to = from + "Bravo".length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from, true)
          : listSelectionTabEdit(before, from, to, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(gfmItems(moved)).toEqual(items);
      expect(edit.map(from)).toBe(moved.indexOf("Bravo"));
      expect(moved.slice(edit.map(from), edit.map(to))).toBe("Bravo");
    });
  }
}

// On a line of three markers, Shift+Tab on the innermost item, Bravo in `  - - - Bravo`, lifts
// Bravo beside its parent, the middle item, and leaves the line with the two outer markers, a line
// of markers whose last item is empty, with no blank line added. Right after an item's words the
// box reads that line as its empty items (`emptyItemChain`), where GFM reads the inner marker as
// the outer item's words (`items`). After a paragraph outside any item the box has no such reading,
// so the read-back refuses the lift and nothing changes. A caret at the start of Bravo's words and
// a selection of them lift Bravo alike and keep the same place and words, where `More` typed is
// the browser's own typing and goes into Bravo's words. GFM reads the items after the key
// (`items`) and after the typing (`typed`).
for (const [before, after, items, typed] of [
  [
    "- Alpha\n  - - - Bravo\n  - Charlie\n- Delta",
    "- Alpha\n  - -\n    - Bravo\n  - Charlie\n- Delta",
    [
      ["Alpha", null, 1, null],
      ["-", "Alpha", 2, null],
      ["Bravo", "-", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["-", "Alpha", 2, null],
      ["MoreBravo", "-", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
  ],
  [
    "> - Alpha\n>   - - - Bravo\n>   - Charlie\n> - Delta",
    "> - Alpha\n>   - -\n>     - Bravo\n>   - Charlie\n> - Delta",
    [
      ["Alpha", null, 1, null],
      ["-", "Alpha", 2, null],
      ["Bravo", "-", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["-", "Alpha", 2, null],
      ["MoreBravo", "-", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
  ],
  [
    "1. Alpha\n   1. 1. 1. Bravo\n   2. Charlie",
    "1. Alpha\n   1. 1.\n      1. Bravo\n   2. Charlie",
    [
      ["Alpha", null, 1, null],
      ["1.", "Alpha", 2, null],
      ["Bravo", "1.", 3, null],
      ["Charlie", "Alpha", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["1.", "Alpha", 2, null],
      ["MoreBravo", "1.", 3, null],
      ["Charlie", "Alpha", 2, null],
    ],
  ],
  [
    "- [ ] Alpha\n  - - - [ ] Bravo\n  - [ ] Charlie\n- [ ] Delta",
    "- [ ] Alpha\n  - -\n    - [ ] Bravo\n  - [ ] Charlie\n- [ ] Delta",
    [
      ["Alpha", null, 1, false],
      ["-", "Alpha", 2, null],
      ["Bravo", "-", 3, false],
      ["Charlie", "Alpha", 2, false],
      ["Delta", null, 1, false],
    ],
    [
      ["Alpha", null, 1, false],
      ["-", "Alpha", 2, null],
      ["MoreBravo", "-", 3, false],
      ["Charlie", "Alpha", 2, false],
      ["Delta", null, 1, false],
    ],
  ],
  [
    "Para\n- - - Bravo",
    "Para\n- - - Bravo",
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 3, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["MoreBravo", "", 3, null],
    ],
  ],
  [
    "- Alpha\n- - - Bravo\n- Charlie",
    "- Alpha\n- -\n  - Bravo\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["MoreBravo", "", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  - Zulu\n  - - - Bravo",
    "- Alpha\n  - Zulu\n  - -\n    - Bravo",
    [
      ["Alpha", null, 1, null],
      ["Zulu", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zulu", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["MoreBravo", "", 3, null],
    ],
  ],
] satisfies readonly (readonly [string, string, readonly GfmItem[], readonly GfmItem[]])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab on the inner item of a line of three markers keeps the line of markers it leaves: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf("Bravo");
      const to = from + "Bravo".length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from, true)
          : listSelectionTabEdit(before, from, to, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(gfmItems(moved)).toEqual(items);
      const caret = edit.map(from);
      expect(caret).toBe(moved.indexOf("Bravo"));
      expect(moved.slice(caret, edit.map(to))).toBe("Bravo");
      expect(listTypingEdit(moved, caret, "More")).toBeUndefined();
      expect(gfmItems(`${moved.slice(0, caret)}More${moved.slice(caret)}`)).toEqual(typed);
    });
  }
}

// After a line of only markers right under an item's words, which Dispatch reads as those words,
// Dispatch holds no earlier item of the lifted item's new list, and reads a number other than 1
// there as more of the words: the lift numbers Bravo 1 above, and the read-back, which also reads
// the written text as Dispatch does, refuses the plan that numbers it on, though the box reads it.
for (const [text, indent] of [
  ["1. Alpha\n   1. 1. Bravo\n   2. Charlie", "   "],
  ["1. Alpha\n   1. 1. 1. Bravo\n   2. Charlie", "      "],
] as const) {
  test(`the read-back refuses a lift numbered on right after a line of only markers: ${JSON.stringify(text)}`, () => {
    const parent = text.indexOf("1. 1. Bravo");
    const lifted = parent + "1. ".length;
    // The line break goes before Bravo's marker and the marker is written apart, as the lift
    // writes them, so Bravo's marker stays its identity.
    const plan = (token: string) =>
      readsBack(
        text,
        [
          { end: lifted, start: parent + "1.".length, text: `\n${indent}` },
          { end: lifted + "1.".length, start: lifted, text: token },
        ],
        [{ at: lifted, marker: token, to: { item: parent, kind: "beside" } }]
      );
    expect(plan("2.")).toBe(false);
    expect(plan("1.")).toBe(true);
  });
}

// Where Dispatch reads the marker of an empty item under an item's words as those words, the block
// the empty item holds must stand right in that item, as the same block: a plan that writes the
// empty item two columns further in, which the box still reads as holding the quote, leaves the
// quote four columns past that item's content in Dispatch's reading, as code, and is refused.
test("the read-back refuses a lift where a held block would read otherwise once its empty item is words", () => {
  const text = "- Zero\n  - Alpha\n  -\n    > q";
  const alpha = text.indexOf("- Alpha");
  const empty = text.indexOf("  -\n") + "  ".length;
  const quote = text.indexOf("    > q");
  const moved = [
    { at: alpha, marker: "-", to: { item: 0, kind: "beside" } },
    { at: empty, marker: "-", to: { item: alpha, kind: "into" } },
  ] as const;
  const lift = { end: alpha, start: alpha - "  ".length, text: "" };
  expect(readsBack(text, [lift], moved)).toBe(true);
  const further = [
    lift,
    { end: empty - "  ".length, start: empty - "  ".length, text: "  " },
    { end: quote, start: quote, text: "  " },
  ];
  expect(readsBack(text, further, moved)).toBe(false);
});

// Tab sinks an empty item under the words of the item above, where Dispatch reads its marker as
// those words. An item numbered past 1 that the empty item holds reads as more of them, and keeps
// its number; held indented code would read as more of them too, so that Tab changes nothing.
for (const [before, after, placed] of [
  ["1. z\n2.\n   2. kid", "1. z\n   1. \n      2. kid", "1. z\n   1. ".length],
  ["1. z\n2.\n       code", "1. z\n2.\n       code", "1. z\n".length],
] as const) {
  test(`Tab on an empty item that holds a block sinks both or changes nothing: ${JSON.stringify(before)}`, () => {
    const caret = before.indexOf("2.");
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(placed);
  });
}

// An item numbered past 1 right after an empty item reads, to Dispatch, as more of the words
// above, before the key as after it. An item Tab puts in its sublist reads, to Dispatch, in the
// item that holds those words, and moves as it does where no blank line stands before it.
for (const before of ["- A\n  1.\n  2. C\n\n  3. |", "- A\n  1.\n  2. C\n  3. |"]) {
  test(`Tab puts an item in the sublist of an item Dispatch reads as words: ${JSON.stringify(before)}`, () => {
    const caret = before.indexOf("3.") + "3.".length;
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const after = before.replace("  3. |", "     1. |");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(after.indexOf("|"));
  });
}

// An empty item that opens a quote's first line under an item's words is no such item: Dispatch
// reads its marker as the word `-` and would read an item Tab puts in it otherwise, so Tab on that
// item changes nothing.
for (const before of ["- a\n  - > - \n    > - b", "- a\n  -\n\n      code\n  - > - \n    > - b"]) {
  test(`Tab keeps an item under an empty item that opens a quote's line: ${JSON.stringify(before)}`, () => {
    const caret = before.indexOf("b");
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(before);
    expect(edit.map(caret)).toBe(caret);
  });
}

// A block outside the move that Dispatch reads as the box does must read the same after the key.
// Tab on the empty `*` puts it under Alpha's words, where Dispatch reads it as more of them; the
// paragraph and the code after it, which Dispatch read in Zero, it would then read in Alpha, so
// Tab changes nothing. Where Dispatch read a block otherwise than the box before the key, as A's
// words that take in the `1.` and `2. C` lines, that block may read otherwise after it.
for (const [before, caret, outdent, after] of [
  [
    "* [ ] Zero\n  * [ ] Alpha\n  *\n  [y]   ```\n    x\n    ```\n  ```\n\n\n\n* [x] ZedBravo\n",
    "* [ ] Zero\n  * [ ] Alpha\n  *".length,
    false,
    "* [ ] Zero\n  * [ ] Alpha\n  *\n  [y]   ```\n    x\n    ```\n  ```\n\n\n\n* [x] ZedBravo\n",
  ],
  ["- A\n  1.\n  2. C", "- A\n  1.\n  2. ".length, true, "- A\n  1.\n- C"],
] as const) {
  test(`a key keeps Dispatch's reading of a block outside the move: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(before === after ? caret : after.indexOf("C"));
  });
}

// Shift+Tab lifts an item of a line of two markers, and the blocks after it go into the lifted
// item. Where Dispatch then reads a later line of two markers as words, a paragraph that goes on
// lazily after that line joins those words, and the lift stands; a table there would join them
// too, as no table, so Shift+Tab changes nothing.
for (const [before, caret, after] of [
  [
    "- a\n  - - \n  b\n  - - \n  b\n  - - \n  b",
    "- a\n  - - ".length,
    "- a\n  -\n  - \n  b\n  - - \n  b\n  - - \n  b",
  ],
  [
    "- a\n  - - \n    1. 1.\n  b\n  - - \n  b",
    "- a\n  - ".length,
    "- a\n- - \n  1. 1. \n  b\n  - - \n  b",
  ],
  [
    "- a\n  - - \n    1. 1.\n  b\n  - - \n  | p | q |\n  | - | - |",
    "- a\n  - ".length,
    "- a\n  - - \n    1. 1.\n  b\n  - - \n  | p | q |\n  | - | - |",
  ],
] as const) {
  test(`Shift+Tab lets only a paragraph go on lazily after a line of markers: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, true);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
  });
}

// A selection end at an empty item's bare marker gets a space only where Tab moves that item: a
// line the key does not move keeps its bytes.
test("Tab over a selection from an empty item it does not move keeps that item's line", () => {
  const before = "- a\n  - - \n    1. 1.\n  b\n- Last x";
  const from = before.indexOf("1. 1.") + "1. 1.".length;
  const edit = listSelectionTabEdit(before, from, before.length, false);
  if (edit === undefined) throw new Error("The key was not taken");
  const after = "- a\n  - - \n    1. 1.\n  b\n  - Last x";
  expect(applyEdit(before, edit)).toBe(after);
  expect([edit.map(from), edit.map(before.length)]).toEqual([from, after.length]);
});

/** The words of each paragraph right in the list item CommonMark reads whose own words are
 *  `words`, or undefined where no item has them. */
function itemParagraphs(markdown: string, words: string): readonly string[] | undefined {
  return firstItem(commonMarkTree(markdown), (item) => itemWords(item) === words)
    ?.children?.filter((child) => child.type === "paragraph")
    .map(paragraphWords);
}

// Shift+Tab lifts an item out of its parent with what follows it there: the later items of its
// list, and the parent's later blocks, such as another sublist or a paragraph, which go in the
// lifted item, where the Proof editor puts them. Each of those blocks' lines moves as far as the
// lifted item's content column stands from the parent's, so the blocks stand as far past the
// lifted item's content column as they stood past the parent's: they stay where they are under a
// parent of the same marker width, and move two columns left under `-   Alpha`. The lift adds no
// blank line before a later sublist. A bare marker there, right under the lifted item's words, is
// its empty item to the box (`emptyItemChain`), though GFM reads it as more of those words
// (`items`); a list numbered from 2 would lose its item there, so the read-back refuses that lift.
// A parent whose marker ends its line has its content one column past the marker, whatever spaces
// follow it. A line of one marker under the parent's later paragraph, which the box reads as an
// empty item there and GFM as that paragraph's underline, goes in the lifted item with it. A caret
// in Bravo and a selection from Alpha's line start into Bravo's words both lift Bravo alone, and
// each later word keeps its characters.
for (const [before, after, items, paragraphs] of [
  [
    "- Alpha\n  - Bravo\n\n  Para",
    "- Alpha\n- Bravo\n\n  Para",
    [
      ["Alpha", null],
      ["Bravo", null],
    ],
    ["Bravo", "Para"],
  ],
  [
    "-   Alpha\n    - Bravo\n\n    Para",
    "-   Alpha\n- Bravo\n\n  Para",
    [
      ["Alpha", null],
      ["Bravo", null],
    ],
    ["Bravo", "Para"],
  ],
  [
    "- Alpha\n  - Bravo\n  1. Charlie\n- Delta",
    "- Alpha\n- Bravo\n  1. Charlie\n- Delta",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["Charlie", "Bravo"],
      ["Delta", null],
    ],
    ["Bravo"],
  ],
  [
    "-  \n  - Bravo\n\n  more",
    "-  \n- Bravo\n\n  more",
    [
      ["", null],
      ["Bravo", null],
    ],
    ["Bravo", "more"],
  ],
  [
    "- Alpha\n  - Bravo\n\n  Para\n  -",
    "- Alpha\n- Bravo\n\n  Para\n  -",
    [
      ["Alpha", null],
      ["Bravo", null],
    ],
    ["Bravo"],
  ],
  [
    "- Alpha\n  - Bravo\n  +\n- Delta",
    "- Alpha\n- Bravo\n  +\n- Delta",
    [
      ["Alpha", null],
      ["Bravo\n+", null],
      ["Delta", null],
    ],
    undefined,
  ],
  [
    "- Alpha\n  - Bravo\n  2. Charlie\n- Delta",
    "- Alpha\n  - Bravo\n  2. Charlie\n- Delta",
    [
      ["Alpha", null],
      ["Bravo", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", null],
    ],
    ["Bravo"],
  ],
  [
    "> - Alpha\n>   - Bravo\n>   +\n> - Delta",
    "> - Alpha\n> - Bravo\n>   +\n> - Delta",
    [
      ["Alpha", null],
      ["Bravo\n+", null],
      ["Delta", null],
    ],
    undefined,
  ],
] satisfies readonly (readonly [string, string, MarkdownItems, readonly string[] | undefined])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab keeps the parent's later blocks in the lifted item: ${JSON.stringify(before)}`, () => {
      const caret = before.indexOf("Bravo") + 3;
      const edit =
        mode === "caret"
          ? listTabEdit(before, caret, true)
          : listSelectionTabEdit(before, 0, caret, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(markdownItems(moved)).toEqual(items);
      expect(itemParagraphs(moved, "Bravo")).toEqual(paragraphs);
      for (const word of ["Bravo", "Charlie", "more", "Delta"]) {
        const at = before.indexOf(word);
        if (at !== -1) expect(edit.map(at + 3)).toBe(moved.indexOf(word) + 3);
      }
    });
  }
}

// Where the lifted item's content column stands elsewhere than the parent's, the parent's later
// blocks move with it, so they read in the lifted item as they read in the parent. The lifted item
// takes the marker of the parent's list and one space after it: under `1.    Alpha` a paragraph six
// columns in goes three columns in under a lifted `2. Bravo`, where at six it would read as
// indented code, and under `- Alpha` a lifted `- Bravo` keeps the parent's content column, so a
// paragraph, a sublist of tasks or a quote two columns in stays there. So it is in a quote. GFM
// reads the items (`items`) and the lifted item's blocks (`blocks`). A caret in Bravo and a
// selection from the text's start into Bravo's words alike.
for (const [before, after, items, blocks] of [
  [
    "- Alpha\n  1. Bravo\n\n  para",
    "- Alpha\n- Bravo\n\n  para",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["Bravo", "para"],
  ],
  [
    "- Alpha\n  1. Bravo\n  - [ ] Charlie\n- Delta",
    "- Alpha\n- Bravo\n  - [ ] Charlie\n- Delta",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
      ["Charlie", "Bravo", 2, false],
      ["Delta", null, 1, null],
    ],
    ["Bravo", "list"],
  ],
  [
    "- Alpha\n  1. Bravo\n\n  more\n- Delta",
    "- Alpha\n- Bravo\n\n  more\n- Delta",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
      ["Delta", null, 1, null],
    ],
    ["Bravo", "more"],
  ],
  [
    "- Alpha\n  1. Bravo\n\n  > quote\n  > more",
    "- Alpha\n- Bravo\n\n  > quote\n  > more",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["Bravo", "blockquote"],
  ],
  [
    "1.    Alpha\n      - Bravo\n\n      Para",
    "1.    Alpha\n2. Bravo\n\n   Para",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["Bravo", "Para"],
  ],
  [
    "> - Alpha\n>   1. Bravo\n>\n>   para",
    "> - Alpha\n> - Bravo\n>\n>   para",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["Bravo", "para"],
  ],
] satisfies readonly (readonly [string, string, readonly GfmItem[], readonly string[]])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab moves the parent's later blocks to the lifted item's content column: ${JSON.stringify(before)}`, () => {
      const caret = before.indexOf("Bravo") + 3;
      const edit =
        mode === "caret"
          ? listTabEdit(before, caret, true)
          : listSelectionTabEdit(before, 0, caret, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(gfmItems(moved)).toEqual(items);
      const bravo = firstItem(gfmTree(moved), (item) => itemWords(item) === "Bravo");
      expect(blockWords(bravo)).toEqual(blocks);
      expect(edit.map(caret)).toBe(moved.indexOf("Bravo") + 3);
    });
  }
}

// A task's box alone on a moved marker line is the empty task's marker, so the key writes one
// space after it, as after a bare marker: in a descendant the item carries, in an item a
// selection moves, and in a descendant of an item Shift+Tab lifts. A box with blanks after it
// keeps them.
for (const [path, before, from, to, outdent, after] of [
  [
    "descendant",
    "- [ ] Alpha\n- [ ] Bravo\n  - [x]",
    "- [ ] Alpha\n- [ ] Br".length,
    "- [ ] Alpha\n- [ ] Br".length,
    false,
    "- [ ] Alpha\n  - [ ] Bravo\n    - [x] ",
  ],
  [
    "descendant with blanks after its box",
    "- [ ] Alpha\n- [ ] Bravo\n  - [x]\t",
    "- [ ] Alpha\n- [ ] Br".length,
    "- [ ] Alpha\n- [ ] Br".length,
    false,
    "- [ ] Alpha\n  - [ ] Bravo\n    - [x]\t",
  ],
  [
    "selection",
    "- [ ] Alpha\n- [x]\n- [ ] Bravo\n\n  <pre>\n  literal\n  </pre>",
    0,
    "- [ ] Alpha\n- [x]\n".length,
    false,
    "- [ ] Alpha\n  - [x] \n- [ ] Bravo\n\n  <pre>\n  literal\n  </pre>",
  ],
  [
    "selection lift",
    "- [ ] Zero\n  - [x]\n\n    more\n- [ ] Bravo",
    0,
    "- [ ] Zero\n  - [x]\n\n    more\n- [ ] Bravo".length,
    true,
    "- [ ] Zero\n- [x] \n\n  more\n- [ ] Bravo",
  ],
  [
    "lifted descendant",
    "- [ ] Alpha\n  - [x] Bravo\n    - [ ] Charlie\n    - [x]\n- [ ] Delta",
    "- [ ] Alpha\n  - [x] Br".length,
    "- [ ] Alpha\n  - [x] Br".length,
    true,
    "- [ ] Alpha\n- [x] Bravo\n  - [ ] Charlie\n  - [x] \n- [ ] Delta",
  ],
] as const) {
  test(`a key writes one space after a moved bare box: ${path}`, () => {
    const edit = listSelectionTabEdit(before, from, to, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
  });
}

// The items Shift+Tab's lifted item takes in join the list of their kind it already ends with,
// whatever its bullet or delimiter, as the editor joins them: one list, numbered on. A list of the
// other kind stays a list of its own.
for (const [before, after] of [
  ["- a0\n  - b0\n    + c0\n  - d0", "- a0\n- b0\n  + c0\n  + d0"],
  ["1. a0\n   1. b0\n      1) c0\n   2. d0", "1. a0\n2. b0\n   1) c0\n   2) d0"],
  ["- a0\n  * b0\n    + c0\n  * d0\n  * e0", "- a0\n- b0\n  + c0\n  + d0\n  + e0"],
  ["- a0\n  - b0\n    1. c0\n  - d0", "- a0\n- b0\n  1. c0\n  - d0"],
  ["1. a0\n   1. b0\n      - c0\n   2. d0", "1. a0\n2. b0\n   - c0\n   1. d0"],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab joins the items it takes in to the lifted item's list of their kind: ${JSON.stringify(before)}`, () => {
      const at = before.indexOf("b0");
      const edit =
        mode === "caret"
          ? listTabEdit(before, at + 1, true)
          : listSelectionTabEdit(before, at, at + 2, true);
      if (edit === undefined) throw new Error("The key was not taken");
      expect(applyEdit(before, edit)).toBe(after);
    });
  }
}

// The blocks after the list go into the lifted item; where they would start in the last item it
// takes in, they go to the lifted item's content column instead, where the editor puts them.
for (const [before, after] of [
  ["- P0\n   - L0\n   - M0\n    + X0", "- P0\n- L0\n  - M0\n  + X0"],
  ["- P0\n    - L0\n    - M0\n     + X0", "- P0\n- L0\n  - M0\n   + X0"],
  ["1. P0\n    - L0\n    - M0\n     + X0", "1. P0\n2. L0\n   - M0\n   + X0"],
  ["- P0\n   - L0\n   - M0\n   + X0", "- P0\n- L0\n  - M0\n   + X0"],
] as const) {
  test(`Shift+Tab keeps the blocks after the list out of the last item it takes in: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, before.indexOf("L0") + 1, true);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
  });
}
