/**
 * Where Tab and Shift+Tab leave the caret or a selection's ends: past the space they write after a
 * bare marker or a task's box, at the start of the item's words or past the opening delimiters of
 * a mark, and inside a link's words or a unit the box keeps whole.
 */

import { expect, test } from "bun:test";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { editMade } from "./textarea-list-edits";
import { expectMarked, itemRuns, markedBox } from "./textarea-list-fixture";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";

// Where Tab or Shift+Tab moves an item and leaves the caret, or an end of a selection, at the one
// place of an empty item whose marker has nothing after it, past the bare marker, it writes the
// space after that marker, and the caret goes past it, where the newline key leaves it, so `Zed`
// typed there is the item's words, an item, where after the bare marker it would make `*Zed`, no
// marker. The box reads the parent's own marker alone under its words as the empty item Tab
// writes there, where CommonMark and the editor read it as more of those words: the key moves that
// item, in a bullet, a `+` and a numbered list alike, for a caret at the line's start and the end
// of a selection there. Where that item is the first of its list, Tab moves nothing and writes
// nothing (`that moves nothing keeps the text and the selection`, `textarea-list-tab.test.ts`).
// The same holds after a task's box, `[ ]` or `[x]`, that ends the empty task's line with no space
// after it: the key writes the space after the box, so `Zed` typed there is the task's words, a
// task, where right after the box it would make `[x]Zed`, no task, for a caret anywhere on that
// line and a selection over it, on Shift+Tab and on Tab. `|` marks the caret, or the selection's
// ends, before and after the key; `typed` is GFM's reading with `Zed` put in at the caret, or at
// the selection's end.
for (const [key, before, after, typed] of [
  [
    "Shift+Tab",
    "* Alpha\n|  *\n* Charlie",
    "* Alpha\n* |\n* Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "+ Alpha\n|  +\n+ Charlie",
    "+ Alpha\n+ |\n+ Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. Alpha\n|   1.\n2. Charlie",
    "1. Alpha\n2. |\n2. Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "* Al|pha\n|  *\n* Charlie",
    "* Al|pha\n* |\n* Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "* Zero\n* Al|pha\n|  *\n* Charlie",
    "* Zero\n  * Al|pha\n    * |\n* Charlie",
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["Zed", "Alpha", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "+ Al|pha\n|  +\n+ Charlie",
    "+ Al|pha\n+ |\n+ Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. Al|pha\n|   1.\n2. Charlie",
    "1. Al|pha\n2. |\n2. Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- [ ] Zero\n  - [x]|\n\n    more\n- [ ] Bravo",
    "- [ ] Zero\n- [x] |\n\n  more\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Zed", null, 1, true],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Shift+Tab",
    "- [ ] Zero\n|  - [x]\n\n    more\n- [ ] Bravo",
    "- [ ] Zero\n- [x] |\n\n  more\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Zed", null, 1, true],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Shift+Tab",
    "- [ ] Zero\n|  - [x]|\n\n    more\n- [ ] Bravo",
    "- [ ] Zero\n- [x] |\n\n  more\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Zed", null, 1, true],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Tab",
    "- [ ] Zero\n- [x]|\n\n  more\n- [ ] Bravo",
    "- [ ] Zero\n  - [x] |\n\n    more\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Zed", "Zero", 2, true],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Tab",
    "- [ ] Zero\n|- [x]|\n\n  more\n- [ ] Bravo",
    "- [ ] Zero\n  - [x] |\n\n    more\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Zed", "Zero", 2, true],
      ["Bravo", null, 1, false],
    ],
  ],
] as const) {
  test(`${key} writes the space after a bare marker or a task's box it leaves the caret past: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = editMade(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
    const end = field.selectionEnd;
    expect(gfmItems(`${field.value.slice(0, end)}Zed${field.value.slice(end)}`)).toEqual(typed);
  });
}

// A caret or selection end in an empty non-task item's padding stands one space past its marker.
for (const [key, before, after] of [
  ["Tab", "- Alpha\n-   | ", "- Alpha\n  - |"],
  ["Tab", "- Alpha\n-\t | ", "- Alpha\n  - |"],
  ["Tab", "1. Alpha\n2.  | ", "1. Alpha\n   1. |"],
  ["Tab", "- Zero\n- Al|pha\n-  |  ", "- Zero\n  - Al|pha\n  - |"],
  ["Tab", "- Alpha\n-  |  \n- Bra|vo", "- Alpha\n  - |\n  - Bra|vo"],
  ["Shift+Tab", "- Alpha\n  -  |  \n  - Bra|vo", "- Alpha\n- |\n- Bra|vo"],
  ["Shift+Tab", "- Al|pha\n  -  |  \n  - Charlie", "- Al|pha\n- |\n  - Charlie"],
  ["Shift+Tab", "- Alpha\n  -\t | ", "- Alpha\n- |"],
] as const) {
  test(`${key} puts a caret or selection end after the first character of an empty item's padding: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = editMade(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
  });
}

// Words that open with a mark keep it: the caret from the marker line ends past its opening
// delimiters, where the editor's caret takes the mark, and the editor stores `* Zero\n  *
// **more**\n* Bravo`.
test("Tab puts an item's marked words on its marker line and the caret inside the mark", () => {
  const field = markedBox("- Zero\n|- \n  **more**\n- Bravo");
  const caret = field.selectionStart;
  const edit = listTabEdit(field.value, caret, false);
  if (edit === undefined) throw new Error("The key was not taken");
  field.value = editMade(field.value, edit);
  field.setSelectionRange(edit.map(caret), edit.map(caret));
  expectMarked(field, "- Zero\n  - **|more**\n- Bravo");
  expect(itemRuns(field.value)).toEqual([
    [null, [["Zero", ""]]],
    [null, [["more", "strong"]]],
    [null, [["Bravo", ""]]],
  ]);
});

// The document editor's caret is always in an item's words: it has no place in the line's indent,
// quote prefix, marker, padding or task box. A caret there ends at the start of the item's words
// after a key that moves the item, as the editor's does, so the words typed next go into the item;
// a key that moves nothing keeps it where it was (`that moves nothing keeps the text and the
// selection`, `textarea-list-tab.test.ts`). An item with no words has one place, after its marker,
// padding and box. A caret already at the words stays on the same characters.
for (const { before, caret, outdent, after, place } of [
  { after: "- Alpha\n  - Bravo", before: "- Alpha\n- Bravo", caret: 8, outdent: false, place: 12 },
  { after: "- Alpha\n  - Bravo", before: "- Alpha\n- Bravo", caret: 9, outdent: false, place: 12 },
  { after: "- Alpha\n  - Bravo", before: "- Alpha\n- Bravo", caret: 10, outdent: false, place: 12 },
  { after: "- Alpha\n- Bravo", before: "- Alpha\n  - Bravo", caret: 8, outdent: true, place: 10 },
  { after: "- Alpha\n- Bravo", before: "- Alpha\n  - Bravo", caret: 9, outdent: true, place: 10 },
  {
    after: "- [ ] Alpha\n  - [x] Bravo",
    before: "- [ ] Alpha\n- [x] Bravo",
    caret: 15,
    outdent: false,
    place: 20,
  },
  {
    after: "> - Alpha\n>   - Bravo",
    before: "> - Alpha\n> - Bravo",
    caret: 10,
    outdent: false,
    place: 16,
  },
  { after: "- Alpha\n  - ", before: "- Alpha\n- ", caret: 8, outdent: false, place: 12 },
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} with the caret at ${caret} ends at the item's words: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(editMade(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(place);
  });
}

// Where an item's words open with strong, emphasis, strikethrough, a link or a full reference link
// `[words][label]`, the editor's caret at their start takes that mark, so the words typed there
// join it; it does not take a code span's. A caret the key moves from before the words on their
// line, with the item, ends past the opening delimiters of those marks, and before a code span's
// backtick. A caret the person put at the start of the words, before those delimiters, or inside
// them, stays where it was, moved only with the text the key changes.
for (const [before, caret, outdent, after, place] of [
  ["- Alpha\n- **Bravo**", 8, false, "- Alpha\n  - **Bravo**", 14],
  ["- Alpha\n- *Bravo*", 9, false, "- Alpha\n  - *Bravo*", 13],
  ["- Alpha\n- ~~Bravo~~", 10, false, "- Alpha\n  - ~~Bravo~~", 12],
  [
    "- Alpha\n- [Bravo](https://example.com)",
    8,
    false,
    "- Alpha\n  - [Bravo](https://example.com)",
    13,
  ],
  ["- Alpha\n- `Bravo`", 8, false, "- Alpha\n  - `Bravo`", 12],
  ["- Alpha\n  - **Bravo**", 8, true, "- Alpha\n- **Bravo**", 12],
  ["- Alpha\n- **Bravo**", 11, false, "- Alpha\n  - **Bravo**", 13],
  ["- Alpha\n- ~~Bravo~~", 11, false, "- Alpha\n  - ~~Bravo~~", 13],
  ["- Alpha\n  - **Bravo**", 13, true, "- Alpha\n- **Bravo**", 11],
  [
    "- Alpha\n- [ref text][r]\n\n[r]: https://example.com",
    8,
    false,
    "- Alpha\n  - [ref text][r]\n\n[r]: https://example.com",
    13,
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} with the caret at ${caret} ends past the opening delimiters of the item's words only from before them: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(editMade(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(place);
  });
}

// A full reference link is a mark over its words, as a link `[words](address)` is: a caret inside
// its words stays there after the key, and the words typed there join the link, as the editor's
// do, while its label stays.
test("Tab keeps a caret inside a full reference link's words", () => {
  const before = "- Alpha\n- [ref text][r]\n\n[r]: https://example.com";
  const edit = listTabEdit(before, 12, false);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = editMade(before, edit);
  expect(moved).toBe("- Alpha\n  - [ref text][r]\n\n[r]: https://example.com");
  expect(edit.map(12)).toBe(14);
  expect(itemRuns(`${moved.slice(0, 14)}Zed${moved.slice(14)}`)).toEqual([
    [null, [["Alpha", ""]]],
    [null, [["rZedef text", "linkReference"]]],
  ]);
});

// The words of a collapsed `[words][]` or shortcut `[words]` reference link are its label, and
// words typed into them would make a label that no definition matches. So a caret the key puts at
// the start of such words stays before the `[`, where the editor's would stand inside the link.
for (const [before, after] of [
  [
    "- Alpha\n- [ref text][]\n\n[ref text]: https://example.com",
    "- Alpha\n  - [ref text][]\n\n[ref text]: https://example.com",
  ],
  [
    "- Alpha\n- [ref text]\n\n[ref text]: https://example.com",
    "- Alpha\n  - [ref text]\n\n[ref text]: https://example.com",
  ],
] as const) {
  test(`Tab with the caret at the line start ends before a collapsed or shortcut reference link: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, 8, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(editMade(before, edit)).toBe(after);
    expect(edit.map(8)).toBe(12);
  });
}

// The editor has no place inside a picture, an inline HTML tag, an escape or a character
// reference, and the box keeps an autolink, a bare web address, a collapsed or shortcut reference
// link, and a code span whose split there would change its code whole too, as one unit. The key
// keeps a caret inside one where it was, moved only with the text the key changes, also where the
// key moves nothing.
for (const [before, caret, after, kept] of [
  [
    "- Alpha\n- a ![alt](https://example.com/a.png) c",
    17,
    "- Alpha\n  - a ![alt](https://example.com/a.png) c",
    19,
  ],
  [
    "- Alpha\n- a ![alt](https://example.com/a.png) c",
    40,
    "- Alpha\n  - a ![alt](https://example.com/a.png) c",
    42,
  ],
  ["- a ![alt](https://example.com/a.png) c", 7, "- a ![alt](https://example.com/a.png) c", 7],
  ["- Alpha\n- a <b>bold</b>", 14, "- Alpha\n  - a <b>bold</b>", 16],
  ["- Alpha\n- a <https://example.com>", 15, "- Alpha\n  - a <https://example.com>", 17],
  ["- Alpha\n- a https://example.com", 25, "- Alpha\n  - a https://example.com", 27],
  [
    "- Alpha\n- [link][]\n\n[link]: https://example.com",
    12,
    "- Alpha\n  - [link][]\n\n[link]: https://example.com",
    14,
  ],
  ["- Alpha\n- a \\*b", 13, "- Alpha\n  - a \\*b", 15],
  ["- Alpha\n- a ``x`y``", 15, "- Alpha\n  - a ``x`y``", 17],
  ["- Alpha\n- x &amp; z", 16, "- Alpha\n  - x &amp; z", 18],
  ["- Alpha\n- x &#123; z", 15, "- Alpha\n  - x &#123; z", 17],
  ["- Alpha\n- x &#x7B; z", 16, "- Alpha\n  - x &#x7B; z", 18],
] as const) {
  test(`Tab with the caret at ${caret} inside a unit keeps the caret there: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(editMade(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(kept);
  });
}

// A name HTML does not know makes no character reference, so `&foo;` is five characters of the
// words, and a caret inside it stays where it stands.
test("Tab keeps a caret inside an unknown name after `&`", () => {
  const edit = listTabEdit("- Alpha\n- x &foo; z", 14, false);
  if (edit === undefined) throw new Error("The key was not taken");
  expect(editMade("- Alpha\n- x &foo; z", edit)).toBe("- Alpha\n  - x &foo; z");
  expect(edit.map(14)).toBe(16);
});
