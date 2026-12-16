import { expect, test } from "bun:test";

import { changesNothing } from "./textarea-list-edits";
import { applyEdit, editorTab } from "./textarea-list-fixture";
import { listSelectionTabEdit } from "./textarea-list-tab";

// A footnote's definition holds the list indented under it, as Dispatch's reading of a stored body
// and the editor read it, so Tab moves an item of that list, and Shift+Tab on its first item
// changes nothing, as the editor's own keys do.
test("Tab moves an item of a list inside a footnote's definition, as the editor does", async () => {
  const text = "[^1]: Note\n\n    - a\n    - b";
  const edit = listSelectionTabEdit(text, text.length, text.length, false);
  expect(edit === undefined ? undefined : applyEdit(text, edit)).toBe(
    "[^1]: Note\n\n    - a\n      - b"
  );
  expect(await editorTab(text, false, ["b", 0])).toBe("[^1]: Note\n\n    * a\n      * b\n");
});

// On a definition's first line its label stands before the list as a quote's `>` does, so its
// items read at the same column there and on the later lines, and Tab moves the second.
test("Tab moves an item of a list that opens on a footnote's first line, as the editor does", async () => {
  const text = "[^1]: - a\n    - b";
  const edit = listSelectionTabEdit(text, text.length, text.length, false);
  expect(edit === undefined ? undefined : applyEdit(text, edit)).toBe("[^1]: - a\n      - b");
  expect(await editorTab(text, false, ["b", 0])).toBe("[^1]: * a\n      * b\n");
});

test("Shift+Tab on the first item of a footnote's list changes nothing, as the editor does", async () => {
  const text = "- a\n[^1]: x\n    - b";
  const edit = listSelectionTabEdit(text, text.length, text.length, true);
  expect(edit !== undefined && changesNothing(edit)).toBe(true);
  expect(await editorTab(text, true, ["b", 0])).toBe("kept");
});

/** `text` after Tab, or Shift+Tab where `outdent`, with the caret at `at`: `kept` where the key is
 *  the box's and changes nothing, undefined where it is the browser's. */
function boxTab(text: string, outdent: boolean, at: number): string | undefined {
  const edit = listSelectionTabEdit(text, at, at, outdent);
  if (edit === undefined) return undefined;
  return changesNothing(edit) ? "kept" : applyEdit(text, edit);
}

// A list on a footnote's first line, where an item holds the definition, a quote holds it, or the
// list opens an item's marker line, stands in the definition: its items read in the definition's
// columns, the label's on its first line and its four on a later one, so Tab and Shift+Tab move
// them as the editor does, and leave the outer item where the editor does.
for (const [text, outdent, at, place, box, editor] of [
  [
    "- x\n\n  [^1]: - a\n        - b\n",
    true,
    28,
    ["b", 1],
    "- x\n\n  [^1]: - a\n      - b\n",
    "* x\n\n  [^1]: * a\n      * b\n",
  ],
  ["- x\n\n  [^1]: - a\n        - b\n", false, 28, ["b", 1], "kept", "kept"],
  ["- x\n- [^1]: - a\n", false, 15, ["a", 1], "kept", "kept"],
  [
    "- [^1]: - a\n        - b",
    true,
    23,
    ["b", 1],
    "- [^1]: - a\n      - b",
    "*\n  [^1]: * a\n      * b\n",
  ],
  [
    "- P\n  [^m]: - a\n      - b\n",
    false,
    25,
    ["b", 1],
    "- P\n  [^m]: - a\n        - b\n",
    "* P\n  [^m]: * a\n        * b\n",
  ],
  [
    "- x\n\n  [^1]: - a\n      - c",
    false,
    26,
    ["c", 1],
    "- x\n\n  [^1]: - a\n        - c",
    "* x\n\n  [^1]: * a\n        * c\n",
  ],
  [
    "- x\n\n  > [^1]: - a\n  >       - b",
    true,
    32,
    ["b", 1],
    "- x\n\n  > [^1]: - a\n  >     - b",
    "* x\n\n  > [^1]: * a\n  >     * b\n",
  ],
  [
    "[^1]: + * Ki\n        - Ju\n      * [x] Li",
    true,
    11,
    ["Ki", 1],
    "[^1]: +\n    + Ki\n      - Ju\n      - [x] Li",
    "[^1]: *\n    * Ki\n      * Ju\n      * [x] Li\n",
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} on a list on a footnote's first line moves its item as the editor does: ${JSON.stringify(text)} at ${at}`, async () => {
    expect(boxTab(text, outdent, at)).toBe(box);
    expect(await editorTab(text, outdent, place)).toBe(editor);
  });
}

// A line of markers alone under an item's words inside a footnote's definition is the box's empty
// item there too, as at the top level, so Tab nests the empty item the newline key writes there and
// Shift+Tab lifts the inner item of a line of two markers, where the editor moves them: its own
// Markdown puts a blank line before such an item, which the box's reading does not need.
for (const [text, outdent, at, place, box, editor] of [
  ["[^1]: - a\n    - ", false, 16, ["", 0], "[^1]: - a\n      - ", "[^1]: * a\n\n      *\n"],
  [
    "[^1]: - Ec1x\n      - - Go2x\n      - De3x",
    true,
    24,
    ["Go2x", 1],
    "[^1]: - Ec1x\n      -\n      - Go2x\n      - De3x",
    "[^1]: * Ec1x\n\n      *\n      * Go2x\n      * De3x\n",
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} reads a line of markers under a footnote's item as its empty item: ${JSON.stringify(text)} at ${at}`, async () => {
    expect(boxTab(text, outdent, at)).toBe(box);
    expect(await editorTab(text, outdent, place)).toBe(editor);
  });
}

// Over a selection, Shift+Tab lifts the items the selection touches that stand one level under an
// item on the definition's first line, read in the definition's columns, and keeps their sublist
// under them, as the editor does.
test("Shift+Tab over a selection in a footnote's list that a quote in an item holds lifts the touched items", async () => {
  const text =
    "- Host\n\n  > [^1]: - De0x\n  >       - In1x\n  >       - De2x\n  >         + Li3x\n  >         + [x] In4x";
  const edit = listSelectionTabEdit(text, text.indexOf("In1x"), text.length, true);
  expect(edit === undefined ? undefined : applyEdit(text, edit)).toBe(
    "- Host\n\n  > [^1]: - De0x\n  >     - In1x\n  >     - De2x\n  >       + Li3x\n  >       + [x] In4x"
  );
  expect(await editorTab(text, true, ["In1x", 0], ["In4x", 4])).toBe(
    "* Host\n\n  > [^1]: * De0x\n  >     * In1x\n  >     * De2x\n  >       * Li3x\n  >       * [x] In4x\n"
  );
});

// A caret before a definition's label, at the line's start or in the marker of the item that holds
// the definition, stands in that item, as the editor's caret does there, which no paragraph place
// reaches: Tab and Shift+Tab move that item, with the definition, and from the label on they move
// the item of the definition's list.
for (const [text, outdent, carets, moved] of [
  ["- x\n- [^1]: - a\n", false, [4, 5], "- x\n  - [^1]: - a\n"],
  ["- x\n  - [^1]: - a\n", true, [6, 7], "- x\n- [^1]: - a\n"],
  ["- x\n- [^1]: - a\n", false, [6], "kept"],
  ["- x\n  - [^1]: - a\n", true, [8], "kept"],
] as const) {
  for (const at of carets) {
    test(`${outdent ? "Shift+Tab" : "Tab"} before or at a footnote's label moves the item that holds it, or none: ${JSON.stringify(text)} at ${at}`, () => {
      expect(boxTab(text, outdent, at)).toBe(moved);
    });
  }
}

// YAML front matter at a text's start is one block, as Dispatch's stored reading and the editor
// read it, so a marker inside it starts no list item, and Tab there is the browser's own.
test("Tab on a line of front matter is no list key", async () => {
  const text = "---\n- a\n- b\n---\nbody";
  const caret = text.indexOf("b\n---");
  expect(listSelectionTabEdit(text, caret + 1, caret + 1, false)).toBeUndefined();
  await expect(editorTab(text, false, ["b", 0])).rejects.toThrow("No paragraph holds b");
});
