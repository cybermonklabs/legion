/**
 * Where Tab and Shift+Tab leave a selection's ends after they move an item, as the Proof editor
 * leaves its selection: two ends at one item's words as one caret past their opening delimiters,
 * an end in a mark's delimiters at the mark's edge, no end before an inner marker the key moves
 * onto a line of its own, a selection's start there past the opening delimiters of the inner
 * item's words, and the end of a selection at the start of the words below a marker line that
 * holds none.
 */

import { expect, test } from "bun:test";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { applyEdit, itemRuns } from "./textarea-list-fixture";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";

// A selection whose two ends stand at one item's words, one before them on their line and one at
// their start, is one caret there, as in the editor, so the key leaves both ends past the opening
// delimiters of the marks the words open with, where the editor's caret stands, and a word typed
// over the selection takes their mark, also on the first line of words below a marker line that
// holds none. `typed` is the editor's Markdown after the same key and `Z` typed over its selection.
for (const [before, from, to, after, ends, typed] of [
  ["- a\n- **q** r", 4, 6, "- a\n  - **q** r", [10, 10], "* a\n  * **Zq** r"],
  ["- a\n- **q** r", 5, 6, "- a\n  - **q** r", [10, 10], "* a\n  * **Zq** r"],
  ["- a\n- *q* r", 4, 6, "- a\n  - *q* r", [9, 9], "* a\n  * *Zq* r"],
  ["- a\n- [link](u) r", 4, 6, "- a\n  - [link](u) r", [9, 9], "* a\n  * [Zlink](u) r"],
  ["- a\n- [x] **q** r", 4, 10, "- a\n  - [x] **q** r", [14, 14], "* a\n  * [x] **Zq** r"],
  ["- a\n-\n  **q** r", 6, 8, "- a\n  - **q** r", [10, 10], "* a\n  * **Zq** r"],
  ["- a\n- \n  **q** r", 7, 9, "- a\n  - **q** r", [10, 10], "* a\n  * **Zq** r"],
  ["> - a\n> -\n>   **q** r", 12, 14, "> - a\n>   - **q** r", [14, 14], "> * a\n>   * **Zq** r"],
  ["- a\n-\n  [x] **q** r", 6, 12, "- a\n  - [x] **q** r", [14, 14], "* a\n  * [x] **Zq** r"],
] as const) {
  test(`Tab leaves a selection that is one caret at an item's words past their opening delimiters: ${JSON.stringify(before)} from ${from} to ${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect([edit.map(from), edit.map(to)]).toEqual([...ends]);
    const over = `${moved.slice(0, edit.map(from))}Z${moved.slice(edit.map(to))}`;
    expect(itemRuns(over)).toEqual(itemRuns(typed));
  });
}

// An end in the opening delimiters of the marks an item's words open with, or inside a code span
// there, stands at their start for the moves, and with the other end before the words the two are
// one caret there: the key leaves both ends past those delimiters, where the editor's caret
// stands, for Tab and Shift+Tab, on the marker line and on the first line of words below a bare
// marker. So the selection never comes back backwards, and a word typed over it takes the mark.
// `typed` is the editor's Markdown after the same key and `Z` typed over its selection.
for (const [before, from, to, outdent, after, ends, typed] of [
  ["- a\n- **q** r", 4, 7, false, "- a\n  - **q** r", [10, 10], "* a\n  * **Zq** r"],
  ["- a\n- ***q*** r", 4, 7, false, "- a\n  - ***q*** r", [11, 11], "* a\n  * ***Zq*** r"],
  ["- a\n- ***q*** r", 4, 8, false, "- a\n  - ***q*** r", [11, 11], "* a\n  * ***Zq*** r"],
  ["- a\n- ~~q~~ r", 4, 7, false, "- a\n  - ~~q~~ r", [10, 10], "* a\n  * ~~Zq~~ r"],
  ["- a\n- [x] **q** r", 4, 11, false, "- a\n  - [x] **q** r", [14, 14], "* a\n  * [x] **Zq** r"],
  ["- a\n-\n  **q** r", 6, 9, false, "- a\n  - **q** r", [10, 10], "* a\n  * **Zq** r"],
  ["- a\n  - **q** r", 4, 9, true, "- a\n- **q** r", [8, 8], "* a\n* **Zq** r"],
  ["- a\n- `code` r", 4, 7, false, "- a\n  - `code` r", [8, 8], "* a\n  * Z`code` r"],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} leaves an end in the words' opening delimiters as the caret past them: ${JSON.stringify(before)} from ${from} to ${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect([edit.map(from), edit.map(to)]).toEqual([...ends]);
    const over = `${moved.slice(0, edit.map(from))}Z${moved.slice(edit.map(to))}`;
    expect(itemRuns(over)).toEqual(itemRuns(typed));
  });
}

// Two ends at the words below a bare marker, one in their opening delimiters, are one caret for
// the moves, and the key leaves both where its Tab leaves that caret, past the delimiters. The
// editor reads the bare marker under `a` as a heading's underline, so the caret's own key judges
// this row.
test("Shift+Tab maps two ends at the words below a bare marker as the caret there", () => {
  const before = "- a\n  -\n    [x] **q** r";
  const edit = listSelectionTabEdit(before, 16, 17, true);
  const caret = listTabEdit(before, 16, true);
  if (edit === undefined || caret === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(before, edit);
  expect(moved).toBe(applyEdit(before, caret));
  expect([edit.map(16), edit.map(17)]).toEqual([caret.map(16), caret.map(16)]);
  expect(`${moved.slice(0, edit.map(16))}Z${moved.slice(edit.map(17))}`).toBe(
    "- a\n-\n  [x] **Zq** r"
  );
});

// On a line of two markers whose outer item stays, Shift+Tab lifts the inner item onto a line of
// its own. An end at the outer item's place, right before the inner marker, goes to the inner
// item's words, never before its marker, so a word typed over the selection is that item's words,
// as in the editor's `*` / `* Z`. An end past the inner marker already stands there, and where the
// outer item lifts too, both markers stay on one line and the end keeps its place. `typed` is the
// text with `Z` typed over the selection the key leaves, and `items` what GFM reads in it.
for (const [before, from, to, after, typed, items] of [
  [
    "- - b",
    0,
    5,
    "-\n- b",
    "-\n- Z",
    [
      ["", null, 1, null],
      ["Z", null, 1, null],
    ],
  ],
  [
    "- - b",
    2,
    5,
    "-\n- b",
    "-\n- Z",
    [
      ["", null, 1, null],
      ["Z", null, 1, null],
    ],
  ],
  [
    "> - - b",
    2,
    7,
    "> -\n> - b",
    "> -\n> - Z",
    [
      ["", null, 1, null],
      ["Z", null, 1, null],
    ],
  ],
  ["[^1]: - - b", 6, 11, "[^1]: -\n    - b", "[^1]: -\n    - Z", []],
  [
    "- > - - b",
    0,
    9,
    "- > -\n  > - b",
    "- > -\n  > - Z",
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Z", "", 2, null],
    ],
  ],
  ["- [^9]: - - b", 9, 13, "- [^9]: -\n      - b", "- [^9]: -\n      - Z", [["", null, 1, null]]],
  [
    "- - b",
    3,
    5,
    "-\n- b",
    "-\n- Z",
    [
      ["", null, 1, null],
      ["Z", null, 1, null],
    ],
  ],
  [
    "- a\n  - - b",
    7,
    11,
    "- a\n- - b",
    "- a\n- Z",
    [
      ["a", null, 1, null],
      ["Z", null, 1, null],
    ],
  ],
] as const) {
  test(`Shift+Tab that lifts the inner item of a line of two markers leaves no end before its marker: ${JSON.stringify(before)} from ${from} to ${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, true);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    const over = `${moved.slice(0, edit.map(from))}Z${moved.slice(edit.map(to))}`;
    expect(over).toBe(typed);
    expect(gfmItems(over)).toEqual(items);
  });
}

// Where the inner item's words open with a mark or a link, a selection's start at the outer item's
// place goes past their opening delimiters, where a word typed over the selection takes the mark
// or the link, as in the editor, in a quote and in a footnote's definition too; the selection's
// end stays where it was. `typed` is the text with `Z` typed over the selection the key leaves,
// and `editor` the editor's Markdown after the same key and `Z` typed over its selection.
for (const [before, from, to, after, ends, typed, editor] of [
  ["- - **bb** r", 0, 7, "-\n- **bb** r", [6, 7], "-\n- **Zb** r", "*\n* **Zb** r"],
  ["- - **bb** r", 2, 7, "-\n- **bb** r", [6, 7], "-\n- **Zb** r", "*\n* **Zb** r"],
  ["- - ***bb*** r", 0, 8, "-\n- ***bb*** r", [7, 8], "-\n- ***Zb*** r", "*\n* ***Zb*** r"],
  ["- - [ll](u) r", 0, 6, "-\n- [ll](u) r", [5, 6], "-\n- [Zl](u) r", "*\n* [Zl](u) r"],
  ["> - - *bb* r", 2, 8, "> -\n> - *bb* r", [9, 10], "> -\n> - *Zb* r", "> *\n> * *Zb* r"],
  [
    "[^1]: - - ~~bb~~ r",
    6,
    13,
    "[^1]: -\n    - ~~bb~~ r",
    [16, 17],
    "[^1]: -\n    - ~~Zb~~ r",
    "[^1]: *\n    * ~~Zb~~ r",
  ],
  [
    "- > - - **bb** r",
    0,
    11,
    "- > -\n  > - **bb** r",
    [14, 15],
    "- > -\n  > - **Zb** r",
    "*\n  > *\n  > * **Zb** r",
  ],
] as const) {
  test(`Shift+Tab that lifts the inner item of a line of two markers takes a start past its words' opening delimiters: ${JSON.stringify(before)} from ${from} to ${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, true);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect([edit.map(from), edit.map(to)]).toEqual([...ends]);
    const over = `${moved.slice(0, edit.map(from))}Z${moved.slice(edit.map(to))}`;
    expect(over).toBe(typed);
    expect(itemRuns(over)).toEqual(itemRuns(editor));
  });
}

// A selection that ends before the words on the first line of words below a marker line that
// holds none ends at their start when the key moves their item, before the opening `[` of a
// link, or the delimiters of a mark, that the words open with: a word typed over the selection
// replaces the lines before those words and keeps the link, as in the editor, where it does not
// take the `[` with it. `typed` is the editor's Markdown after the same key and `Z` typed over
// its selection.
for (const [before, from, to, outdent, after, ends, typed] of [
  [
    "- Alpha\n- - [Bold](https://x.y)\n  - \n    [text](https://x.y)\n- Charlie",
    0,
    37,
    true,
    "- Alpha\n-\n- [Bold](https://x.y)\n  - [text](https://x.y)\n- Charlie",
    [2, 36],
    "* Z[text](https://x.y)\n* Charlie",
  ],
  [
    "- [ ] Alpha\n  - [ ] [Bold](https://x.y)\n  - [ ] \n    [text](https://x.y)\n- [ ] Charlie",
    0,
    49,
    true,
    "- [ ] Alpha\n- [ ] [Bold](https://x.y)\n  - [ ] [text](https://x.y)\n- [ ] Charlie",
    [6, 46],
    "* [ ] Z[text](https://x.y)\n* [ ] Charlie",
  ],
  [
    "- Alpha\n- [Bold\u00a0](https://x.y)\n- \n  [\u00a0more](https://x.y)\n- Charlie",
    0,
    34,
    false,
    "- Alpha\n  - [Bold\u00a0](https://x.y)\n- \n  [\u00a0more](https://x.y)\n- Charlie",
    [2, 38],
    "* Z[\u00a0more](https://x.y)\n* Charlie",
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} keeps the end of a selection before the opening of the words below a marker line: ${JSON.stringify(before)} from ${from} to ${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect([edit.map(from), edit.map(to)]).toEqual([...ends]);
    const over = `${moved.slice(0, edit.map(from))}Z${moved.slice(edit.map(to))}`;
    expect(itemRuns(over)).toEqual(itemRuns(typed));
  });
}
