/**
 * Where Tab and Shift+Tab leave a selection's ends after they move an item, as the Proof editor
 * leaves its selection: two ends at one item's words as one caret past their opening delimiters,
 * no end before an inner marker the key moves onto a line of its own, and the end of a selection
 * at the start of the words below a marker line that holds none.
 */

import { expect, test } from "bun:test";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { applyEdit, itemRuns } from "./textarea-list-fixture";
import { listSelectionTabEdit } from "./textarea-list-tab";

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
