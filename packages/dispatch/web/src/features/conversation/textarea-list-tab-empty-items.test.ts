/**
 * Tab and Shift+Tab around empty items: a line of markers alone under an item's words, which the
 * box reads as empty items, an empty item that a blank line ends, and the items and paragraphs
 * written after one.
 */

import { expect, test } from "bun:test";

import { codeValues, gfmItems, gfmTree, outline } from "../../__tests__/markdown-list-items";
import { changesNothing } from "./textarea-list-edits";
import { applyEdit, expectMarked, itemDepth, markedBox } from "./textarea-list-fixture";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";

for (const [id, block, moved] of [
  ["B-fence", "  ```\n  x\n  ```", "    ```\n    x\n    ```"],
  ["B-quote", "  > q", "    > q"],
  ["B-indented", "      code", "        code"],
  ["B-heading", "  # h", "    # h"],
  ["B-html", "  <div>\n  x\n  </div>", "    <div>\n    x\n    </div>"],
  ["B-table", "  | a |\n  | - |\n  | b |", "    | a |\n    | - |\n    | b |"],
  ["B-break", "  ***", "    ***"],
  ["B-list2", "  2. kid", "    2. kid"],
] as const) {
  for (const blank of ["", "\n"]) {
    test(`${id}: Tab adds no blank line and keeps an existing one: ${JSON.stringify(blank)}`, () => {
      const before = `- z\n${blank}-\n${block}`;
      const caret = 5 + blank.length;
      const edit = listTabEdit(before, caret, false);
      if (edit === undefined) throw new Error("The key was not taken");
      expect(applyEdit(before, edit)).toBe(`- z\n${blank}  - \n${moved}`);
      expect(edit.map(caret)).toBe(8 + blank.length);
    });
  }
}

for (const [id, before, caret, after, placed] of [
  ["J-words", "- z\n-\n  more", 5, "- z\n  - more", 8],
  ["J-box", "- z\n- [ ]\n  more", 9, "- z\n  - [ ] more", 12],
  ["J-list", "- z\n-\n  - kid", 5, "- z\n  - - kid", 8],
] as const) {
  test(`${id}: an existing marker-line join remains available`, () => {
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(placed);
  });
}

for (const [id, before, caret, after, placed] of [
  ["E-empty", "- z\n-", 5, "- z\n  - ", 8],
  ["C-chain", "- z\n- -", 4, "- z\n  - - ", 8],
  ["C-chain-quote", "- z\n- -\n    > q", 4, "- z\n  - - \n      > q", 8],
  [
    "C-chain-fence",
    "- z\n- -\n    ```\n    x\n    ```",
    4,
    "- z\n  - - \n      ```\n      x\n      ```",
    8,
  ],
] as const) {
  test(`${id}: the boxed chain bound depends only on the marker line`, () => {
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(placed);
  });
}

for (const [id, before, caret] of [
  ["C-chain-inner", "- z\n- -", 7],
  ["C-chain-quote-inner", "- z\n- -\n    > q", 7],
  ["A1-1-inner", "- z\n-\t- b", 9],
] as const) {
  test(`${id}: Tab leaves the first inner item and its caret unchanged`, () => {
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(changesNothing(edit)).toBe(true);
    expect(applyEdit(before, edit)).toBe(before);
    expect(edit.map(caret)).toBe(caret);
  });
}

for (const [id, before, caret, after, placed, items] of [
  [
    "K-tab-code",
    "- a\n\n      code\n- ",
    18,
    "- a\n\n      code\n- ",
    18,
    [
      ["a", null, 1, null],
      ["", null, 1, null],
    ],
  ],
  [
    "K-tab-fence",
    "- a\n\n  ```\n  code\n  ```\n- ",
    26,
    "- a\n\n  ```\n  code\n  ```\n  - ",
    28,
    [
      ["a", null, 1, null],
      ["", "a", 2, null],
    ],
  ],
] as const) {
  test(`${id}: Tab reads an empty item through Dispatch's indented-code rule`, () => {
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const written = applyEdit(before, edit);
    expect(written).toBe(after);
    expect(edit.map(caret)).toBe(placed);
    expect(gfmItems(written)).toEqual(items);
    expect(codeValues(written)).toEqual(["code"]);
  });
}

// A line of markers alone directly under an item's words reads as empty items in the box,
// whichever markers it holds: a single `+`, `*`, `1.`, `1)` or `2.` as well as the parent's
// marker. Tab on the first item of that sublist changes nothing; Shift+Tab lifts it beside its
// parent. An item under such an empty item stands in it, so Shift+Tab lifts it beside that empty
// item, one level, where GFM reads the line of one `-` as the underline of the words above. A
// marker with words that cannot interrupt a paragraph, such as `2. Bravo`, still reads as the
// parent's words, and the keys move that parent. GFM reads a marker-only line as words until the
// key lifts it, where it reads as an item. `|` marks the caret before and after the key.
for (const [key, before, after, items] of [
  [
    "Shift+Tab",
    "- Alpha\n  +|\n- Charlie",
    "- Alpha\n- |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zulu\n- Alpha\n  +|\n- Charlie",
    "- Zulu\n- Alpha\n  +|\n- Charlie",
    [
      ["Zulu", null, 1, null],
      ["Alpha\n+", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zulu\n- Alpha\n  +|\n- Charlie",
    "- Zulu\n- Alpha\n- |\n- Charlie",
    [
      ["Zulu", null, 1, null],
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Alpha\n  *|\n- Charlie",
    "- Alpha\n- |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Alpha\n  1.|\n- Charlie",
    "- Alpha\n- |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zulu\n- Alpha\n  2.|\n- Charlie",
    "- Zulu\n- Alpha\n  2.|\n- Charlie",
    [
      ["Zulu", null, 1, null],
      ["Alpha\n2.", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zulu\n- Alpha\n  2. Bravo|\n- Charlie",
    "- Zulu\n  - Alpha\n    2. Bravo|\n- Charlie",
    [
      ["Zulu", null, 1, null],
      ["Alpha\n2. Bravo", "Zulu", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. Alpha\n   1)|\n2. Charlie",
    "1. Alpha\n2. |\n2. Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. Alpha\n   +|\n2. Charlie",
    "1. Alpha\n2. |\n2. Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- [ ] Alpha\n  +|\n- [x] Charlie",
    "- [ ] Alpha\n- |\n- [x] Charlie",
    [
      ["Alpha", null, 1, false],
      ["", null, 1, null],
      ["Charlie", null, 1, true],
    ],
  ],
  [
    "Shift+Tab",
    "> - Alpha\n>   +|\n> - Charlie",
    "> - Alpha\n> - |\n> - Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Alpha\n  - Bravo\n    +|\n- Charlie",
    "- Alpha\n  - Bravo\n  - |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["Bravo", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- - Alpha\n    +|\n- Charlie",
    "- - Alpha\n  - |\n- Charlie",
    [
      ["", null, 1, null],
      ["Alpha", "", 2, null],
      ["", "", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zulu\n- Alpha\n\n  Para\n  +|\n- Charlie",
    "- Zulu\n- Alpha\n\n  Para\n  +|\n- Charlie",
    [
      ["Zulu", null, 1, null],
      ["Alpha", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Alpha\n  -\n    - Bravo|",
    "- Alpha\n  -\n  - Bravo|",
    [
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ],
  ],
] as const) {
  test(`${key} reads a marker-only line as empty items and a marker with words as words: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const caret = field.selectionStart;
    const edit = listTabEdit(field.value, caret, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(field.value, edit);
    field.setSelectionRange(edit.map(caret), edit.map(caret));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual(items);
  });
}

// An empty item that opens with a blank line holds nothing more: a paragraph after the blank line
// is no part of it, in GFM and in the editor, but a block of what holds the list. Tab moves only
// its marker line, whether it lands under Zero's words or after Zero's sublist, and the paragraph
// stays where GFM read it, at the column of the blocks that hold the list, where the item Tab
// makes the list's last does not take it in: the editor stores the first row as `* Zero\n\n
// *\n\nmore\n\n* Bravo`. While the moved item is empty, GFM reads its marker under Zero's words as a
// heading underline, where the editor writes a blank line before it; `typed` is GFM's reading with
// `Zed` typed at the caret, the editor's, and the kinds of the blocks of the text follow.
for (const [before, after, typed] of [
  [
    "- Zero\n- |\n\nmore\n- Bravo",
    "- Zero\n  - |\n\nmore\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Zed", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n  - Kid\n- |\n\nmore\n- Bravo",
    "- Zero\n  - Kid\n  - |\n\nmore\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Kid", "Zero", 2, null],
      ["Zed", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
] as const) {
  test(`Tab leaves the paragraph after an empty item where GFM reads it: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const caret = field.selectionStart;
    const edit = listTabEdit(field.value, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(field.value, edit);
    field.setSelectionRange(edit.map(caret), edit.map(caret));
    expectMarked(field, after);
    const end = field.selectionEnd;
    const words = `${field.value.slice(0, end)}Zed${field.value.slice(end)}`;
    expect(gfmItems(words)).toEqual(typed);
    expect(gfmTree(words).children?.map((block) => block.type)).toEqual([
      "list",
      "paragraph",
      "list",
    ]);
  });
}

// An item written after an empty item and a blank line is an item of the empty item's list to GFM,
// though it stands at or past the empty item's content column: an item that holds nothing ends at
// a blank line under its marker line. Tab on such an item puts it in the empty item, as the Proof
// editor does, and the blank lines between the two go, since they would end the empty item before
// it: the item goes to the empty item's content column from one, two or three spaces in, in a
// bullet and a numbered list and in a quote, wherever the caret stands on its line and for a
// selection of its words alone, and never stays outside with a new indent. A paragraph after the
// list stays where it stands, left of the empty item's content column, where it stays out of the
// list; one at or past that column would go on with the item and Tab changes nothing
// (`textarea-list-tab-blocks.test.ts`). The editor stores the bullet rows as
// `* Alpha\n\n* * Bravo\n\nPara` and the numbered rows as `1. Alpha\n\n2. 1. Bravo\n\nPara`. GFM
// reads the items and the blocks as the editor's, right after the key and with `Zed` typed at the
// caret or over the selection, where Bravo's words then read `typed`. `|` marks the caret, or the
// selection's ends, before and after the key.
for (const [before, after, blocks, typed] of [
  [
    "- Alpha\n-\n\n - Bra|vo\n\n Para",
    "- Alpha\n-\n  - Bra|vo\n\n Para",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "- Alpha\n-\n\n  - Bra|vo\n\nPara",
    "- Alpha\n-\n  - Bra|vo\n\nPara",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "- Alpha\n-\n\n   - Bra|vo\n\nPara",
    "- Alpha\n-\n  - Bra|vo\n\nPara",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "1. Alpha\n2.\n\n 3. Bra|vo\n\n Para",
    "1. Alpha\n2.\n   1. Bra|vo\n\n Para",
    'list(ordered)[item(p:"Alpha"), item(list(ordered)[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "1. Alpha\n2.\n\n  3. Bra|vo\n\n  Para",
    "1. Alpha\n2.\n   1. Bra|vo\n\n  Para",
    'list(ordered)[item(p:"Alpha"), item(list(ordered)[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "1. Alpha\n2.\n\n   3. Bra|vo\n\nPara",
    "1. Alpha\n2.\n   1. Bra|vo\n\nPara",
    'list(ordered)[item(p:"Alpha"), item(list(ordered)[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "> - Alpha\n> -\n>\n>  - Bra|vo\n>\n>  Para",
    "> - Alpha\n> -\n>   - Bra|vo\n>\n>  Para",
    'quote[list[item(p:"Alpha"), item(list[item(p:"Bravo")])], p:"Para"]',
    "BraZedvo",
  ],
  [
    "> - Alpha\n> -\n>\n>   - Bra|vo\n>\n> Para",
    "> - Alpha\n> -\n>   - Bra|vo\n>\n> Para",
    'quote[list[item(p:"Alpha"), item(list[item(p:"Bravo")])], p:"Para"]',
    "BraZedvo",
  ],
  [
    "> - Alpha\n> -\n>\n>    - Bra|vo\n>\n> Para",
    "> - Alpha\n> -\n>   - Bra|vo\n>\n> Para",
    'quote[list[item(p:"Alpha"), item(list[item(p:"Bravo")])], p:"Para"]',
    "BraZedvo",
  ],
  [
    "- Alpha\n-\n\n|  - Bravo\n\nPara",
    "- Alpha\n-\n  - |Bravo\n\nPara",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "ZedBravo",
  ],
  [
    "- Alpha\n-\n\n  - Bravo|\n\nPara",
    "- Alpha\n-\n  - Bravo|\n\nPara",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "BravoZed",
  ],
  [
    "- Alpha\n-\n\n  - |Bra|vo\n\nPara",
    "- Alpha\n-\n  - |Bra|vo\n\nPara",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "Zedvo",
  ],
  [
    "1. Alpha\n2.\n\n   3. B|rav|o\n\nPara",
    "1. Alpha\n2.\n   1. B|rav|o\n\nPara",
    'list(ordered)[item(p:"Alpha"), item(list(ordered)[item(p:"Bravo")])] / p:"Para"',
    "BZedo",
  ],
] as const) {
  test(`Tab puts an item written after an empty item and a blank line in that item: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, false);
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual([
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ]);
    expect(outline(field.value)).toBe(blocks);
    const words = `${field.value.slice(0, field.selectionStart)}Zed${field.value.slice(field.selectionEnd)}`;
    expect(gfmItems(words)).toEqual([
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      [typed, "", 2, null],
    ]);
  });
}

// A selection from Alpha's words, or from the empty item, to the words of such a later item moves
// both into Alpha, as the Proof editor does: the empty item goes in Alpha's sublist, and the later
// item, which then stands at Alpha's content column after it, goes there too with no change of its
// indent. The paragraph after the list stays where it stands, out of the list. The editor stores
// the first row as `* Alpha\n\n  *\n  * Bravo\n\nPara`. Until words are typed in the empty item,
// GFM reads its marker under Alpha's words as a heading underline, or a number there as more of
// those words, where the editor writes a blank line before it, and Bravo already stands in Alpha's
// item there. With `Zed` typed in the empty item, whose line `empty` is, GFM reads the items and
// the blocks as the editor's. `|` marks the selection's ends, before and after the key.
for (const [before, after, empty, blocks] of [
  [
    "- Al|pha\n-\n\n  - Bra|vo\n\nPara",
    "- Al|pha\n  - \n\n  - Bra|vo\n\nPara",
    "  - ",
    'list[item(p:"Alpha", list[item(p:"Zed"), item(p:"Bravo")])] / p:"Para"',
  ],
  [
    "- Alpha\n-|\n\n  - Bra|vo\n\nPara",
    "- Alpha\n  - |\n\n  - Bra|vo\n\nPara",
    "  - ",
    'list[item(p:"Alpha", list[item(p:"Zed"), item(p:"Bravo")])] / p:"Para"',
  ],
  [
    "1. Al|pha\n2.\n\n   3. Bra|vo\n\nPara",
    "1. Al|pha\n   1. \n\n   1. Bra|vo\n\nPara",
    "   1. ",
    'list(ordered)[item(p:"Alpha", list(ordered)[item(p:"Zed"), item(p:"Bravo")])] / p:"Para"',
  ],
  [
    "> - Al|pha\n> -\n>\n>   - Bra|vo\n>\n> Para",
    "> - Al|pha\n>   - \n>\n>   - Bra|vo\n>\n> Para",
    ">   - ",
    'quote[list[item(p:"Alpha", list[item(p:"Zed"), item(p:"Bravo")])], p:"Para"]',
  ],
] as const) {
  test(`Tab over a selection from an earlier item to an item written after an empty item and a blank line moves both: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, false);
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
    expect(itemDepth(field.value, "Bravo")).toBe(2);
    const typed = field.value.replace(`\n${empty}\n`, `\n${empty.trimEnd()} Zed\n`);
    expect(gfmItems(typed)).toEqual([
      ["Alpha", null, 1, null],
      ["Zed", "Alpha", 2, null],
      ["Bravo", "Alpha", 2, null],
    ]);
    expect(outline(typed)).toBe(blocks);
  });
}
