/**
 * Tab and Shift+Tab at a caret: which item moves and how far, one level, with its subtree and its
 * later lines; a bare marker and a new empty item; the inner item of a line of two markers; and
 * where the key is the browser's own or is taken with no change.
 */

import { expect, test } from "bun:test";
import { maxBlockNesting } from "@legion/proof-editor/block-nesting";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { editMade } from "./textarea-list-edits";
import { applyListKey, expectMarked, itemDepth, markedBox } from "./textarea-list-fixture";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";

for (const [before, after, outdent] of [
  ["- Parent\n  - Child\n- Target", "- Parent\n  - Child\n  - Target", false],
  ["9. Parent\n   1. Child\n10. Target", "9. Parent\n   1. Child\n   10. Target", false],
  ["10. Parent\n    1. Child\n11. Target", "10. Parent\n    1. Child\n    11. Target", false],
  [" - Parent\n- Target", " - Parent\n   - Target", false],
  ["-  Parent\n- Target", "-  Parent\n   - Target", false],
  ["10.  Parent\n11. Target", "10.  Parent\n     1. Target", false],
  [
    "- [ ] Parent\n  - [x] Child\n- [ ] Target",
    "- [ ] Parent\n  - [x] Child\n  - [ ] Target",
    false,
  ],
  [
    "- Parent\n- Target\n  continuation\n\n  - Descendant\n- Tail",
    "- Parent\n  - Target\n    continuation\n\n    - Descendant\n- Tail",
    false,
  ],
  [
    "10. Parent\n    - Target\n      - Descendant\n11. Tail",
    "10. Parent\n11. Target\n    - Descendant\n11. Tail",
    true,
  ],
  [
    "- Parent\n  - Before\n  - Target\n    more\n- Tail",
    "- Parent\n  - Before\n- Target\n  more\n- Tail",
    true,
  ],
  ["- Parent\n- Target\n  - > -\tb", "- Parent\n  - Target\n    - > - b", false],
] as const) {
  test(`moves only the item subtree: ${JSON.stringify(before)}`, () => {
    const caret = before.indexOf("Target") + 3;
    const edit = listTabEdit(before, caret, outdent);
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No list edit");
    expect(editMade(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(after.indexOf("Target") + 3);
  });
}

test("indent preserves the selected text through a following sibling", () => {
  const before = "- Before\n- Target\n- Tail";
  const edit = listTabEdit(before, 14, false);
  expect(edit).toBeDefined();
  if (edit === undefined) throw new Error("No list edit");
  const after = editMade(before, edit);
  const selection = [edit.map(14), edit.map(22)] as const;
  expect(after).toBe("- Before\n  - Target\n- Tail");
  expect(selection).toEqual([16, 24]);
  expect(after.slice(...selection)).toBe("get\n- Ta");
});

for (const continuation of ["continuation", " continuation"]) {
  test(`outdent keeps continuation text: ${JSON.stringify(continuation)}`, () => {
    const before = `- Parent\n  - Target\n${continuation}\n- Tail`;
    const caret = before.indexOf("Target") + 3;
    const edit = listTabEdit(before, caret, true);
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No list edit");
    const after = editMade(before, edit);
    const continuationStart = before.indexOf("continuation");
    const selection = [
      edit.map(continuationStart + 3),
      edit.map(before.indexOf("Tail") + 2),
    ] as const;
    expect(after).toBe("- Parent\n- Target\ncontinuation\n- Tail");
    expect(edit.map(caret)).toBe(14);
    expect(edit.map(continuationStart)).toBe(18);
    expect(selection).toEqual([21, 35]);
    expect(after.slice(...selection)).toBe("tinuation\n- Ta");
  });
}

for (const text of [
  "```md\n- Before\n- Target\n```",
  "    - Before\n    - Target",
  "Before\n\nTarget\n---",
  "Plain Target line",
]) {
  test(`keeps native Tab outside a list: ${JSON.stringify(text)}`, () => {
    expect(listTabEdit(text, text.indexOf("Target") + 3, false)).toBeUndefined();
  });
}

test("top-level outdent leaves the list marker intact", () => {
  expect(listTabEdit("- Before\n- Target", 14, true)?.replacement).toBe("");
});

for (const text of [
  "- Target\n- Next",
  "- Parent\n  - Target\n- Next",
  "- Before\n\nA paragraph\n\n- Target",
]) {
  test(`consumes Tab on a first sibling without an edit: ${JSON.stringify(text)}`, () => {
    const edit = listTabEdit(text, text.indexOf("Target") + 3, false);
    expect(edit?.replacement).toBe("");
    expect(edit?.map(3)).toBe(3);
  });
}

// Tab nests the item one level, in the Markdown CommonMark reads. An ordered list interrupts a
// paragraph only when it starts at 1, so a numbered item indented under a sibling with no sublist
// yet must open a list that can, or its line becomes more of the sibling's paragraph and the item
// is gone. A list in a quote is a list too, and a tab after a marker reaches the next tab stop.
for (const before of [
  "1. Before\n2. Target\n3. After",
  "9. Before\n10. Target\n11. After",
  "1) Before\n2) Target",
  "1. Before\n\n   more\n2. Target",
  "> - Before\n> - Target",
  "-\tBefore\n-\tTarget",
]) {
  test(`Tab nests the item under its previous sibling: ${JSON.stringify(before)}`, () => {
    expect(itemDepth(before, "Target")).toBe(1);
    const after = applyListKey(before, before.indexOf("Target") + 3, false);
    expect(after).toBeDefined();
    expect(itemDepth(after ?? "", "Target")).toBe(2);
    expect(itemDepth(after ?? "", "Before")).toBe(1);
  });
}

// Tab indents a new empty item, Shift+Tab then outdents it rather than moving the focus, and
// the text typed next lands in the item at the level the keys left it.
for (const [parent, marker] of [
  ["- Parent", "- "],
  ["1. Parent", "2. "],
] as const) {
  test(`a new empty item takes Tab and then Shift+Tab: ${JSON.stringify(marker)}`, () => {
    const empty = `${parent}\n${marker}`;
    const indented = applyListKey(empty, empty.length, false);
    expect(indented).toBeDefined();
    if (indented === undefined) return;
    expect(itemDepth(`${indented}Typed`, "Typed")).toBe(2);
    const outdented = applyListKey(indented, indented.length, true);
    expect(outdented).toBeDefined();
    expect(itemDepth(`${outdented ?? ""}Typed`, "Typed")).toBe(1);
  });
}

// A bare marker, with no space after it, nested on the line after its parent's words is no list
// item to CommonMark: `-` underlines the parent's words as a heading, and `*` or `1.` is more of
// them. Tab nests a bare marker, and Shift+Tab still finds a nested one, so the focus stays in the
// box, and outdents it. Either key writes the space after the bare marker that words typed into
// the item need, as the newline key does. An outdent gives the item the marker of the list it
// joins, as it does for a marker with a space: after `1. Parent` the item is `2.`.
for (const [before, nested, outdented] of [
  ["- Parent\n-", "- Parent\n  -", "- Parent\n- "],
  ["* Parent\n*", "* Parent\n  *", "* Parent\n* "],
  ["1. Parent\n2.", "1. Parent\n   1.", "1. Parent\n2. "],
] as const) {
  test(`Tab nests a bare marker and Shift+Tab outdents it: ${JSON.stringify(before)}`, () => {
    expect(applyListKey(before, before.length, false)).toBe(`${nested} `);
    const after = applyListKey(nested, nested.length, true);
    expect(after).toBe(outdented);
    expect(itemDepth(after ?? "", "Parent")).toBe(1);
    expect(itemDepth(after ?? "", "")).toBe(1);
  });
}

// Shift+Tab outdents its own item and changes no other item's level. The item's later
// siblings stay at their level as its children, as the Proof editor's lift leaves them: a
// document stores `2. Charlie\n   1. Delta` for the first row. Left as they were, `   3. Delta`
// becomes more of Charlie's paragraph, and `  2. Charlie` follows Bravo out to the first level.
for (const [before, word, later] of [
  ["1. Alpha\n   1. Bravo\n   2. Charlie\n   3. Delta", "Charlie", "Delta"],
  ["- Alpha\n  1. Bravo\n  2. Charlie", "Bravo", "Charlie"],
] as const) {
  test(`Shift+Tab keeps a later sibling's level: ${JSON.stringify(before)}`, () => {
    expect(itemDepth(before, later)).toBe(2);
    const after = applyListKey(before, before.indexOf(word) + 3, true);
    expect(after).toBeDefined();
    expect(itemDepth(after ?? "", word)).toBe(1);
    expect(itemDepth(after ?? "", later)).toBe(2);
  });
}

// Where the key moves nothing, as Tab on the first item of a list, Shift+Tab on an item at the
// first level, and Tab at a bare marker the box reads as the first item of its parent's sublist,
// the key is taken, and the text, the caret and the selection stay where they were: no move to the
// start of the item's words, and no space after a bare marker, which go with a move of the item.
// That holds for a caret at the line's start, in the marker, in a task's box, before a mark's or a
// link's delimiters and on a marker line whose words open on the next line, and for an end of a
// selection there. `|` marks the caret, or the selection's ends, before and after the key.
for (const [key, before] of [
  ["Tab", "|- Alpha\n- Bravo"],
  ["Tab", "-| Alpha\n- Bravo"],
  ["Tab", "- [|x] Alpha\n- Bravo"],
  ["Tab", "|- **Bravo**"],
  ["Tab", "|- [ref text][r]\n\n[r]: https://example.com"],
  ["Tab", "- |\n  more\n- Bravo"],
  ["Tab", "* Alpha\n|  *\n* Charlie"],
  ["Tab", "* Alpha\n  *|\n* Charlie"],
  ["Tab", "+ Alpha\n|  +\n+ Charlie"],
  ["Tab", "1. Alpha\n|   1.\n2. Charlie"],
  ["Shift+Tab", "- Alpha\n|- Bravo"],
  ["Shift+Tab", "- Alpha\n-| Bravo"],
  ["Tab", "|- Alpha|\n- Bravo"],
  ["Tab", "- Al|pha\n-| Bravo"],
  ["Shift+Tab", "- Alpha\n|- Bra|vo"],
] as const) {
  test(`${key} that moves nothing keeps the text and the selection: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = editMade(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, before);
  });
}

// On a line of two markers, a caret past the place after the first marker stands in the inner
// item, as the editor's does, and the keys move that item. It is the first item of its list, so
// Tab moves nothing, and Shift+Tab lifts it out after the item it stood in, which is left empty,
// with the items after it in its list as its children. An item after it moves by it. The lifted
// item's new line keeps the line's quotes, and a quote with no blank after its `>` takes one there
// where spaces follow it, so the lifted item stays in each item the line stands in.
for (const [before, caret, outdent, after, place, items] of [
  [
    "- One\n- - Bravo",
    10,
    false,
    "- One\n- - Bravo",
    10,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ],
  ],
  [
    "- One\n- 1. Bravo",
    11,
    false,
    "- One\n- 1. Bravo",
    11,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ],
  ],
  [
    "1. One\n2. - Bravo",
    12,
    false,
    "1. One\n2. - Bravo",
    12,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ],
  ],
  [
    "- One\n- - ",
    10,
    false,
    "- One\n- - ",
    10,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
    ],
  ],
  [
    "- - Bravo",
    6,
    true,
    "-\n- Bravo",
    6,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- - Bravo",
    3,
    true,
    "-\n- Bravo",
    4,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- - Bravo\n  - Kid\n  more",
    4,
    true,
    "-\n- Bravo\n  - Kid\n  more",
    4,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
      ["Kid\nmore", "Bravo", 2, null],
    ],
  ],
  [
    "1. One\n2. - Bravo",
    12,
    true,
    "1. One\n2.\n3. Bravo",
    13,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "1. - Bravo",
    5,
    true,
    "1.\n2. Bravo",
    6,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- 1. Bravo",
    5,
    true,
    "-\n- Bravo",
    4,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- - - Bravo",
    6,
    true,
    "- -\n  - Bravo",
    8,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
  ],
  [
    "- - ",
    4,
    true,
    "-\n- ",
    4,
    [
      ["", null, 1, null],
      ["", null, 1, null],
    ],
  ],
  [
    "> - - Bravo",
    6,
    true,
    "> -\n> - Bravo",
    8,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    ">- - Bravo",
    5,
    true,
    ">-\n>- Bravo",
    6,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    ">- > - - Bravo",
    9,
    true,
    ">- > -\n>   > - Bravo",
    15,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
  ],
  [
    "- - A\n  - B",
    10,
    false,
    "- - A\n    - B",
    12,
    [
      ["", null, 1, null],
      ["A", "", 2, null],
      ["B", "A", 3, null],
    ],
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} with the caret at ${caret} on a line of two markers moves the inner item: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = editMade(before, edit);
    expect(moved).toBe(after);
    expect(edit.map(caret)).toBe(place);
    expect(gfmItems(moved)).toEqual(items);
  });
}

// At the nesting limit Tab moves nothing: it is taken, and the text and a caret at the item's line
// start stay as they were.
test("Tab at the nesting limit keeps the text and the caret", () => {
  const levels = maxBlockNesting / 2;
  const lines = Array.from(
    { length: levels },
    (_, index) => `${"  ".repeat(index)}- Level${index}`
  );
  lines.push(`${"  ".repeat(levels - 1)}- Target`);
  const before = lines.join("\n");
  const caret = before.lastIndexOf("\n") + 1;
  const edit = listTabEdit(before, caret, false);
  if (edit === undefined) throw new Error("The key was not taken");
  expect(edit.replacement).toBe("");
  expect(edit.map(caret)).toBe(caret);
});

// A list marker alone on the line right under an item's words is a setext underline to GFM, which
// then reads those words as a heading, but the box reads them as the item's paragraph and the
// marker as the empty item Tab writes there: Tab on those words moves the item with that item.
test("Tab moves an item whose words a bare marker under them underlines in GFM", () => {
  const text = "- Zero\n- Alpha\n  - ";
  const caret = text.indexOf("Al") + 2;
  const edit = listSelectionTabEdit(text, caret, caret, false);
  if (edit === undefined) throw new Error("The key was not taken");
  expect(editMade(text, edit)).toBe("- Zero\n  - Alpha\n    - ");
});

// `[X]` alone on its marker line asks for no task in the editor (`taskFromBox`), which holds it as
// the item's words: Tab and Shift+Tab move the item with those words, and the caret keeps its
// place in them, where a caret before them stands at their start, as the editor's caret does. GFM
// reads the words `[X]` in the moved item (`items`). `|` marks the caret before the key and after
// it.
for (const [before, outdent, after, items] of [
  [
    "- Alpha\n|- [X] ",
    false,
    "- Alpha\n  - |[X] ",
    [
      ["Alpha", null, 1, null],
      ["[X]", "Alpha", 2, null],
    ],
  ],
  [
    "- Alpha\n- [|X] ",
    false,
    "- Alpha\n  - [|X] ",
    [
      ["Alpha", null, 1, null],
      ["[X]", "Alpha", 2, null],
    ],
  ],
  [
    "- Alpha\n  - |[X] ",
    true,
    "- Alpha\n- |[X] ",
    [
      ["Alpha", null, 1, null],
      ["[X]", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  - [X]| ",
    true,
    "- Alpha\n- [X]| ",
    [
      ["Alpha", null, 1, null],
      ["[X]", null, 1, null],
    ],
  ],
  [
    "- [x] One\n  - [|X]",
    true,
    "- [x] One\n- [|X]",
    [
      ["One", null, 1, true],
      ["[X]", null, 1, null],
    ],
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} moves an item whose words are an uppercase box alone with its caret in them: ${JSON.stringify(before)}`, () => {
    const caret = before.indexOf("|");
    const text = before.replace("|", "");
    const edit = listTabEdit(text, caret, outdent);
    if (edit === undefined) throw new Error("No list edit");
    const moved = editMade(text, edit);
    expect(moved).toBe(after.replace("|", ""));
    expect(edit.map(caret)).toBe(after.indexOf("|"));
    expect(gfmItems(moved)).toEqual(items);
  });
}
