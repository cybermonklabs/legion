/**
 * Where each end of a selection stands for Tab and Shift+Tab, as the Proof editor reads it:
 * inside a picture, a character reference or a mark's delimiters, in a marker or a task's box, on
 * a line that only looks like a marker or another later line of an item's words, at an item's line
 * start or the end of its words; so which items the selection touches, and where its ends go after
 * the key.
 */

import { expect, test } from "bun:test";

import { gfmItems, type MarkdownItems, markdownItems } from "../../__tests__/markdown-list-items";
import { applyEdit, editorTab, expectMarked, itemRuns, markedBox } from "./textarea-list-fixture";
import { listSelectionTabEdit } from "./textarea-list-tab";

// The editor has no place inside a picture, so an end of a selection inside one stands at its
// nearer edge for the moves: before a picture that opens an item's words, which holds none of
// them, and after a picture that ends them, which holds none of the words after it. So a selection
// from Two's words to inside the start of Three's picture moves Two alone, as one to inside the
// end of One's moves Two alone. One that ends inside the end of Three's picture holds Three's words
// and moves Three too. After the key each end stays where the person put it, moved only with the
// text the key changes.
for (const [before, from, to, outdent, after, items, ends] of [
  [
    "- One\n- Two\n- ![alt](https://example.com/a.png) Three",
    8,
    21,
    false,
    "- One\n  - Two\n- ![alt](https://example.com/a.png) Three",
    [
      ["One", null],
      ["Two", "One"],
      [" Three", null],
    ],
    [10, 23],
  ],
  [
    "- One\n- Two\n- ![alt](https://example.com/a.png) Three",
    8,
    45,
    false,
    "- One\n  - Two\n  - ![alt](https://example.com/a.png) Three",
    [
      ["One", null],
      ["Two", "One"],
      [" Three", "One"],
    ],
    [10, 49],
  ],
  [
    "- P\n  - One ![alt](https://example.com/a.png)\n  - Two",
    40,
    53,
    true,
    "- P\n  - One ![alt](https://example.com/a.png)\n- Two",
    [
      ["P", null],
      ["One ", "P"],
      ["Two", null],
    ],
    [40, 51],
  ],
] satisfies readonly (readonly [
  string,
  number,
  number,
  boolean,
  string,
  MarkdownItems,
  readonly [number, number],
])[]) {
  test(`a selection ending inside a picture moves the items up to its nearer edge: ${JSON.stringify(before)} ${from}..${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(markdownItems(moved)).toEqual(items);
    expect([edit.map(from), edit.map(to)]).toEqual(ends);
  });
}

// The editor holds a character reference as the one character it stands for, so an end of a
// selection inside one stands at its nearer edge, before it where both are as near, for the moves,
// and stays where the person put it after the key. A selection from inside the end of Bravo's
// `&amp;` to Charlie's words holds none of Bravo's words and lifts Charlie alone; one from inside
// its start holds Bravo's `&` and lifts Bravo too.
for (const [before, from, to, after, items, ends] of [
  [
    "- Alpha\n  - Bravo &amp;\n  - Charlie",
    22,
    30,
    "- Alpha\n  - Bravo &amp;\n- Charlie",
    [
      ["Alpha", null],
      ["Bravo &", "Alpha"],
      ["Charlie", null],
    ],
    [22, 28],
  ],
  [
    "- Alpha\n  - Bravo &amp;\n  - Charlie",
    19,
    30,
    "- Alpha\n- Bravo &amp;\n- Charlie",
    [
      ["Alpha", null],
      ["Bravo &", null],
      ["Charlie", null],
    ],
    [17, 26],
  ],
] satisfies readonly (readonly [
  string,
  number,
  number,
  string,
  MarkdownItems,
  readonly [number, number],
])[]) {
  test(`a selection end inside a character reference moves the items up to its nearer edge: ${JSON.stringify(before)} ${from}..${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, true);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(markdownItems(moved)).toEqual(items);
    expect([edit.map(from), edit.map(to)]).toEqual(ends);
  });
}

// The editor has no place in a mark's delimiters: an end in a mark's closing delimiters, or at
// the end of its marked words, stands at the end of the mark, and one in its opening delimiters,
// or at the start of its words, at its start. So a selection from inside the closing delimiters
// of the link, full reference link, strong or code span that ends Bravo's words, the link's
// address and the reference's label included, to Charlie's words holds none of Bravo's words, and
// Shift+Tab lifts Charlie alone; a selection from Bravo's words to just inside Charlie's opening
// delimiters holds none of Charlie's words, and Shift+Tab lifts Bravo alone. The ends stay where
// the person put them.
for (const [before, from, to, after, items, ends] of [
  [
    "- Alpha\n  - Bravo [link text](https://example.com)\n    - Charlie\n  - Delta\n- Echo",
    32,
    60,
    "- Alpha\n  - Bravo [link text](https://example.com)\n  - Charlie\n  - Delta\n- Echo",
    [
      ["Alpha", null],
      ["Bravo ", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [32, 58],
  ],
  [
    "- Alpha\n  - Bravo [link text](https://example.com)\n    - Charlie\n  - Delta\n- Echo",
    28,
    60,
    "- Alpha\n  - Bravo [link text](https://example.com)\n  - Charlie\n  - Delta\n- Echo",
    [
      ["Alpha", null],
      ["Bravo ", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [28, 58],
  ],
  [
    "- Alpha\n  - Bravo **Bold text**\n    - Charlie\n  - Delta\n- Echo",
    30,
    41,
    "- Alpha\n  - Bravo **Bold text**\n  - Charlie\n  - Delta\n- Echo",
    [
      ["Alpha", null],
      ["Bravo ", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [30, 39],
  ],
  [
    "- Alpha\n  - Bravo **Bold text**\n    - Charlie\n  - Delta\n- Echo",
    29,
    41,
    "- Alpha\n  - Bravo **Bold text**\n  - Charlie\n  - Delta\n- Echo",
    [
      ["Alpha", null],
      ["Bravo ", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [29, 39],
  ],
  [
    "- Alpha\n  - Bravo `code text`\n    - Charlie\n  - Delta\n- Echo",
    28,
    39,
    "- Alpha\n  - Bravo `code text`\n  - Charlie\n  - Delta\n- Echo",
    [
      ["Alpha", null],
      ["Bravo code text", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [28, 37],
  ],
  [
    "1. Alpha\n   1. Bravo `code text`\n      1. Charlie\n   2. Delta\n2. Echo",
    31,
    45,
    "1. Alpha\n   1. Bravo `code text`\n   2. Charlie\n   2. Delta\n2. Echo",
    [
      ["Alpha", null],
      ["Bravo code text", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [31, 42],
  ],
  [
    "1. Alpha\n   1. Bravo `code text`\n      1. Charlie\n   2. Delta\n2. Echo",
    31,
    58,
    "1. Alpha\n   1. Bravo `code text`\n   2. Charlie\n2. Delta\n2. Echo",
    [
      ["Alpha", null],
      ["Bravo code text", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", null],
      ["Echo", null],
    ],
    [31, 52],
  ],
  [
    "1. Alpha\n   1. Bravo `code text`\n      1. Charlie\n   2. Delta\n2. Echo",
    31,
    67,
    "1. Alpha\n   1. Bravo `code text`\n   2. Charlie\n2. Delta\n2. Echo",
    [
      ["Alpha", null],
      ["Bravo code text", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", null],
      ["Echo", null],
    ],
    [31, 61],
  ],
  [
    "- Alpha\n  - Bravo\n  - **Charlie**\n- Delta",
    14,
    23,
    "- Alpha\n- Bravo\n  - **Charlie**\n- Delta",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["", "Bravo"],
      ["Delta", null],
    ],
    [12, 21],
  ],
  [
    "- Alpha\n  - Bravo\n  - [Charlie](https://example.com)\n- Delta",
    14,
    23,
    "- Alpha\n- Bravo\n  - [Charlie](https://example.com)\n- Delta",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["", "Bravo"],
      ["Delta", null],
    ],
    [12, 21],
  ],
  [
    "- Alpha\n  - Bravo [a][reference]\n    - Charlie\n  - Delta\n- Echo\n\n[reference]: https://example.com",
    21,
    42,
    "- Alpha\n  - Bravo [a][reference]\n  - Charlie\n  - Delta\n- Echo\n\n[reference]: https://example.com",
    [
      ["Alpha", null],
      ["Bravo ", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [21, 40],
  ],
  [
    "- Alpha\n  - Bravo\n  - [Charlie][r]\n- Delta\n\n[r]: https://example.com",
    14,
    23,
    "- Alpha\n- Bravo\n  - [Charlie][r]\n- Delta\n\n[r]: https://example.com",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["", "Bravo"],
      ["Delta", null],
    ],
    [12, 21],
  ],
] satisfies readonly (readonly [
  string,
  number,
  number,
  string,
  MarkdownItems,
  readonly [number, number],
])[]) {
  test(`Shift+Tab reads a selection end in a mark's delimiters at the mark's edge: ${JSON.stringify(before)} ${from}..${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, true);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(markdownItems(moved)).toEqual(items);
    expect([edit.map(from), edit.map(to)]).toEqual(ends);
  });
}

/** The items One to Four after a key that moves Two alone: Tab puts it under One, and Shift+Tab
 *  lifts it out of One with Three under it. CommonMark without GFM, which `markdownItems` reads,
 *  takes a task's box as the first of an item's words; `box` is that box. */
function twoAlone(outdent: boolean, box: string): MarkdownItems {
  const one = `${box}One`;
  const two = `${box}Two`;
  const three = `${box}Three`;
  const four = `${box}Four`;
  if (outdent) {
    return [
      [one, null],
      [two, null],
      [three, two],
      [four, null],
    ];
  }
  return [
    [one, null],
    [two, one],
    [three, null],
    [four, null],
  ];
}

// A selection touches an item only where it holds part of the item's words, as the Proof editor's
// `touchesParagraph` reads a paragraph: the item's marker, a task's box and the line break before
// the item are no words. Shift+ArrowDown from the start of Two's words ends the selection at the
// start of Three's words, where the editor moves Two alone, as it does for a selection that ends
// inside Three's marker or box or at its line's start. Each row selects from the start of Two's
// words to where each of its stops starts, and the key keeps the selection from the start of
// Two's words to as far before Three's words.
for (const { after, box, outdent, stops, text } of [
  {
    after: "- One\n  - Two\n- Three\n- Four",
    box: "",
    outdent: false,
    stops: ["Three", " Three", "- Three"],
    text: "- One\n- Two\n- Three\n- Four",
  },
  {
    after: "1. One\n   1. Two\n3. Three\n4. Four",
    box: "",
    outdent: false,
    stops: ["Three", ". Three"],
    text: "1. One\n2. Two\n3. Three\n4. Four",
  },
  {
    after: "- [ ] One\n  - [ ] Two\n- [ ] Three\n- [ ] Four",
    box: "[ ] ",
    outdent: false,
    stops: ["Three", " Three", "] Three", "[ ] Three"],
    text: "- [ ] One\n- [ ] Two\n- [ ] Three\n- [ ] Four",
  },
  {
    after: "> - One\n>   - Two\n> - Three\n> - Four",
    box: "",
    outdent: false,
    stops: ["Three", " Three", "- Three", "> - Three"],
    text: "> - One\n> - Two\n> - Three\n> - Four",
  },
  {
    after: "- One\n- Two\n  - Three\n- Four",
    box: "",
    outdent: true,
    stops: ["Three", " Three", "- Three"],
    text: "- One\n  - Two\n  - Three\n- Four",
  },
  {
    after: "1. One\n2. Two\n   1. Three\n2. Four",
    box: "",
    outdent: true,
    stops: ["Three", ". Three"],
    text: "1. One\n   1. Two\n   2. Three\n2. Four",
  },
  {
    after: "- [ ] One\n- [ ] Two\n  - [ ] Three\n- [ ] Four",
    box: "[ ] ",
    outdent: true,
    stops: ["Three", " Three", "] Three", "[ ] Three"],
    text: "- [ ] One\n  - [ ] Two\n  - [ ] Three\n- [ ] Four",
  },
  {
    after: "> - One\n> - Two\n>   - Three\n> - Four",
    box: "",
    outdent: true,
    stops: ["Three", " Three", "- Three"],
    text: "> - One\n>   - Two\n>   - Three\n> - Four",
  },
] as const) {
  for (const stop of stops) {
    test(`a selection ending where ${JSON.stringify(stop)} starts moves Two alone: ${JSON.stringify(text)}`, () => {
      const from = text.indexOf("Two");
      const to = text.indexOf(stop, from);
      const edit = listSelectionTabEdit(text, from, to, outdent);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(text, edit);
      expect(moved).toBe(after);
      expect(markdownItems(moved)).toEqual(twoAlone(outdent, box));
      expect(edit.map(from)).toBe(moved.indexOf("Two"));
      // An end before Three's words, on its line, goes to their start, as the editor's would.
      expect(edit.map(to)).toBe(moved.indexOf("Three"));
    });
  }
}

// The editor has no selectable marker: both ends of a marker-only selection stand at the
// item's words, where the caret moves that item. The source selection stays on the moved line.
for (const { box, flat, nested } of [
  {
    box: "",
    flat: "- One\n- Two\n- Three",
    nested: "- One\n  - Two\n- Three",
  },
  {
    box: "[ ] ",
    flat: "- [ ] One\n- [ ] Two\n- [ ] Three",
    nested: "- [ ] One\n  - [ ] Two\n- [ ] Three",
  },
  {
    box: "",
    flat: "> - One\n> - Two\n> - Three",
    nested: "> - One\n>   - Two\n> - Three",
  },
] as const) {
  for (const [outdent, before, after] of [
    [false, flat, nested],
    [true, nested, flat],
  ] as const) {
    test(`a marker-only selection moves Two with ${outdent ? "Shift+Tab" : "Tab"}: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf("\n") + 1;
      const to = before.indexOf("Two");
      const edit = listSelectionTabEdit(before, from, to, outdent);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(markdownItems(moved)).toEqual([
        [`${box}One`, null],
        [`${box}Two`, outdent ? null : `${box}One`],
        [`${box}Three`, null],
      ]);
      expect(moved.lastIndexOf("\n", edit.map(from) - 1)).toBe(
        moved.lastIndexOf("\n", moved.indexOf("Two") - 1)
      );
      expect(edit.map(to)).toBe(moved.indexOf("Two"));
    });
  }
}

// An end in the next item's marker maps to its word start, which holds none of its words, and
// goes there after the key, as the editor's would.
for (const [before, outdent, after, items] of [
  [
    "- Zero\n- One\n- Two\n- Three",
    false,
    "- Zero\n  - One\n- Two\n- Three",
    [
      ["Zero", null],
      ["One", "Zero"],
      ["Two", null],
      ["Three", null],
    ],
  ],
  [
    "- Zero\n  - One\n  - Two",
    true,
    "- Zero\n- One\n  - Two",
    [
      ["Zero", null],
      ["One", null],
      ["Two", "One"],
    ],
  ],
] satisfies readonly (readonly [string, boolean, string, MarkdownItems])[]) {
  test(`a selection from One's words to the next item's marker moves One alone: ${JSON.stringify(before)}`, () => {
    const from = before.indexOf("One") + 1;
    const to = before.indexOf("- Two") + 1;
    const edit = listSelectionTabEdit(before, from, to, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(markdownItems(moved)).toEqual(items);
    expect(edit.map(from)).toBe(moved.indexOf("One") + 1);
    expect(edit.map(to)).toBe(moved.indexOf("Two"));
  });
}

// The outer of two markers that share a line opens its item with no words, and the editor gives
// that item one place, before the inner item. An end at the line's start, or right after the
// first marker, stands at that place; only an end past it, inside the inner marker, stands at the
// inner item's words. So a selection from the line's start to the end of Alpha moves the outer
// item, Alpha in it, as the editor moves it.
for (const [before, from, to, outdent, after, items] of [
  [
    "- A\n- - Alpha\n- Tail",
    4,
    13,
    false,
    "- A\n  - - Alpha\n- Tail",
    [
      ["A", null],
      ["", "A"],
      ["Alpha", ""],
      ["Tail", null],
    ],
  ],
  [
    "- P\n  - A\n  - - Alpha\n  - Tail",
    10,
    21,
    true,
    "- P\n  - A\n- - Alpha\n  - Tail",
    [
      ["P", null],
      ["A", "P"],
      ["", null],
      ["Alpha", ""],
      ["Tail", ""],
    ],
  ],
] satisfies readonly (readonly [string, number, number, boolean, string, MarkdownItems])[]) {
  test(`a selection from the start of a line of markers moves its outer item: ${JSON.stringify(before)}`, () => {
    const edit = listSelectionTabEdit(before, from, to, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(markdownItems(moved)).toEqual(items);
    expect(edit.map(to)).toBe(moved.indexOf("Alpha") + "Alpha".length);
  });
}

// The box reads `- - ` under A as an item with an empty first paragraph that holds an empty item.
// An end at its line's start reaches that item's one place, so the selection touches it, and
// Shift+Tab lifts it, with its empty item, beside A, where it takes in Tail, the later item of A's
// list; A, which stands in no other item, stays. The start before A's words goes to their start.
test("a selection ending at the start of a line of markers lifts that line's item", () => {
  const text = "- A\n  - - \n  - Tail";
  const edit = listSelectionTabEdit(text, 0, 4, true);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(text, edit);
  expect(moved).toBe("- A\n- - \n  - Tail");
  expect(markdownItems(moved)).toEqual([
    ["A", null],
    ["", null],
    ["", ""],
    ["Tail", ""],
  ]);
  expect([edit.map(0), edit.map(4)]).toEqual([2, 6]);
});

// GFM's words start one space or tab after a task's box, so of the two spaces after Three's box
// the second is the first of Three's words. A selection from the start of Two's words to Three's
// line start, into its box or to the space after it, ends before them: Tab moves Two alone, and
// the end goes to the start of Three's words, the second space, as the editor's would.
for (const stop of ["- [ ]  Three", "]  Three", "  Three"]) {
  test(`a selection ending where ${JSON.stringify(stop)} starts leaves a task whose words start with a space`, () => {
    const text = "- [ ] One\n- [ ] Two\n- [ ]  Three\n- [ ] Four";
    const from = text.indexOf("Two");
    const to = text.indexOf(stop, from);
    const edit = listSelectionTabEdit(text, from, to, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(text, edit);
    expect(moved).toBe("- [ ] One\n  - [ ] Two\n- [ ]  Three\n- [ ] Four");
    expect(edit.map(from)).toBe(moved.indexOf("Two"));
    expect(edit.map(to)).toBe(moved.indexOf(" Three"));
  });
}

// `2.` alone under A's words reads as an empty item of A in the box, though CommonMark reads it as
// more of A's words, since a list that starts at 2 cannot interrupt a paragraph. A selection from
// that line's start to B touches that empty item, the first of its list, which Tab leaves, and B,
// which goes into A after it. The start goes to the empty item's one place; the key writes no
// space after its bare marker, since it does not move that line.
test("a selection starting on a marker-only line under an item's words moves the items after it", () => {
  const text = "- Z\n- A\n  2.\n- B";
  const from = text.indexOf("2.") - 2;
  const edit = listSelectionTabEdit(text, from, text.length, false);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(text, edit);
  expect(moved).toBe("- Z\n- A\n  2.\n  - B");
  expect(markdownItems(moved)).toEqual([
    ["Z", null],
    ["A\n2.", null],
    ["B", "A\n2."],
  ]);
  expect(edit.map(from)).toBe(moved.indexOf("2.") + 2);
});

// A later line of an item's words, lazy or indented, holds those words, as the editor's paragraph
// holds them with its line break as a space: a selection that starts or ends there touches that
// item, and Tab and Shift+Tab move it with every other item the selection touches, as the editor
// moves them. A selection whose ends both stand inside a character reference on such a line, the
// first one in the editor, stands at its nearer edge, before it, for the moves: a caret there,
// which moves that item too. The ends stay where the person put them. `|` marks the ends, before
// and after the key.
for (const [key, before, after, items] of [
  [
    "Tab",
    "- Zero\n- Al|pha\n- Bravo\n  mo|re\n- Charlie",
    "- Zero\n  - Al|pha\n  - Bravo\n    mo|re\n- Charlie",
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["Bravo\nmore", "Zero", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- Alpha\n  mo|re\n- Bra|vo\n- Charlie",
    "- Zero\n  - Alpha\n    mo|re\n  - Bra|vo\n- Charlie",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Bravo", "Zero", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zero\n  - Alpha\n    mo|re\n  - Bra|vo\n- Charlie",
    "- Zero\n- Alpha\n  mo|re\n- Bra|vo\n- Charlie",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Bravo", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- Alpha\n  mo|re|\n- Bravo",
    "- Zero\n  - Alpha\n    mo|re|\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- Alpha\n  a&|a|mp;b\n- Bravo",
    "- Zero\n  - Alpha\n    a&|a|mp;b\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\na&b", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
] as const) {
  test(`${key} over a selection with an end on a later line of an item's words moves the items it touches: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual(items);
  });
}

/** A box's text whose lines are `rows`, each after `prefix`, the quotes its list stands in. */
function quotedLines(prefix: string, ...rows: string[]): string {
  return rows.map((row) => prefix + row).join("\n");
}

// A task's box can end its line, and the task's words then start on the next line.
for (const [prefix, boxLine, words] of [
  ["", "- [ ]", "[ ]\nThree"],
  ["> ", "- [x] ", "[x]\nThree"],
] as const) {
  test(`a selection ending where a task's words start under its box moves Two alone: ${JSON.stringify(prefix + boxLine)}`, () => {
    const text = quotedLines(prefix, "- [ ] One", "- [ ] Two", boxLine, "  Three", "- [ ] Four");
    const from = text.indexOf("Two");
    const to = text.indexOf("Three");
    const edit = listSelectionTabEdit(text, from, to, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(text, edit);
    expect(moved).toBe(
      quotedLines(prefix, "- [ ] One", "  - [ ] Two", boxLine, "  Three", "- [ ] Four")
    );
    expect(markdownItems(moved)).toEqual([
      ["[ ] One", null],
      ["[ ] Two", "[ ] One"],
      [words, null],
      ["[ ] Four", null],
    ]);
    expect(edit.map(from)).toBe(moved.indexOf("Two"));
    expect(edit.map(to)).toBe(moved.indexOf("Three"));
  });
}

// A selection that starts at the end of an item's words holds none of them, so it leaves that
// item: Tab moves Three alone, under Two.
test("a selection that starts at the end of an item's words leaves that item", () => {
  const text = "- One\n- Two\n- Three\n- Four";
  const from = text.indexOf("Two") + "Two".length;
  const to = text.indexOf("Three") + "Three".length;
  const edit = listSelectionTabEdit(text, from, to, false);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(text, edit);
  expect(moved).toBe("- One\n- Two\n  - Three\n- Four");
  expect(markdownItems(moved)).toEqual([
    ["One", null],
    ["Two", null],
    ["Three", "Two"],
    ["Four", null],
  ]);
  expect(edit.map(from)).toBe(moved.indexOf("Two") + "Two".length);
  expect(edit.map(to)).toBe(moved.indexOf("Three") + "Three".length);
});

// A selection over paragraphs alone touches no list item, so the browser keeps Tab and moves
// the focus.
test("a selection that touches no list item leaves Tab to the browser", () => {
  const text = "Intro\n\nMore\n\n- One";
  const to = text.indexOf("More") + "More".length;
  expect(listSelectionTabEdit(text, 0, to, false)).toBeUndefined();
});

// An empty item holds one place, after its marker, as an empty paragraph does in the Proof
// editor. An end at the item's line start maps to that place, and goes there after the key, so
// both it and an end after the marker touch the empty item. Tab moves First and the empty item
// under Zero.
for (const prefix of ["", "> "]) {
  test(`a selection ending at an empty item's line start or after its marker includes it: ${JSON.stringify(prefix)}`, () => {
    const before = quotedLines(prefix, "- Parent", "  - Zero", "  - First", "  - ", "  - Tail");
    const from = before.indexOf("First");
    const tab = (to: number) => {
      const edit = listSelectionTabEdit(before, from, to, false);
      if (edit === undefined) throw new Error("The key was not taken");
      const after = applyEdit(before, edit);
      expect(edit.map(from)).toBe(after.indexOf("First"));
      return { after, to: edit.map(to) };
    };
    const atLineStart = tab(before.indexOf(`\n${prefix}  - \n`) + 1);
    expect(atLineStart.after).toBe(
      quotedLines(prefix, "- Parent", "  - Zero", "    - First", "    - ", "  - Tail")
    );
    expect(markdownItems(atLineStart.after)).toEqual([
      ["Parent", null],
      ["Zero", "Parent"],
      ["First", "Zero"],
      ["", "Zero"],
      ["Tail", "Parent"],
    ]);
    expect(atLineStart.to).toBe(
      atLineStart.after.indexOf(`\n${prefix}    - \n`) + `\n${prefix}    - `.length
    );
    const afterMarker = tab(before.indexOf(`\n${prefix}  - Tail`));
    expect(afterMarker.after).toBe(
      quotedLines(prefix, "- Parent", "  - Zero", "    - First", "    - ", "  - Tail")
    );
    expect(markdownItems(afterMarker.after)).toEqual([
      ["Parent", null],
      ["Zero", "Parent"],
      ["First", "Zero"],
      ["", "Zero"],
      ["Tail", "Parent"],
    ]);
    expect(afterMarker.to).toBe(afterMarker.after.indexOf(`\n${prefix}  - Tail`));
  });
}

// An end in a marker, or at the end of a marker line that holds none of its item's words, stands
// where a caret there does, at the start of those words, also where other prefixes open the line
// before the item's marker: another item's marker, a quote's `>` or a definition's label, and
// those nested. A selection from there to the start of those words is a caret there: the key
// changes nothing where the item cannot move, at its holder's first level or first in its list,
// and moves it where it can, as the editor does. A top-level definition and a plain list read as
// before. The editor's selection stands at the start of the words `a`.
for (const [before, from, to, outdent, after] of [
  ["- [^9]: 99. [ ]\n          a", 9, 26, false, "- [^9]: 99. [ ]\n          a"],
  ["- [^9]: 99. [ ]\n          a", 9, 26, true, "- [^9]: 99. [ ]\n          a"],
  ["- [^9]: 99. [ ]\n          a", 15, 26, false, "- [^9]: 99. [ ]\n          a"],
  ["- [^9]: 99. [ ]\n          a", 15, 26, true, "- [^9]: 99. [ ]\n          a"],
  ["- [^9]: 1. a", 9, 11, false, "- [^9]: 1. a"],
  ["- > 1. a", 5, 7, true, "- > 1. a"],
  ["> - [^9]: 1. a", 11, 13, true, "> - [^9]: 1. a"],
  ["- > > 1. a", 7, 9, true, "- > > 1. a"],
  ["- > - - a", 7, 8, true, "- > -\n  > - a"],
  ["- [^9]: - - a", 11, 12, true, "- [^9]: -\n      - a"],
  ["- - [^9]: - - a", 13, 14, true, "- - [^9]: -\n        - a"],
  ["[^9]: 1. a", 7, 9, false, "[^9]: 1. a"],
  ["1. a", 1, 3, false, "1. a"],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} over a selection from an item's marker to its words acts as a caret there: ${JSON.stringify(before)} from ${from} to ${to}`, async () => {
    const edit = listSelectionTabEdit(before, from, to, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    const editor = await editorTab(before, outdent, ["a", 0]);
    if (moved === before) expect(editor).toBe("kept");
    else expect(gfmItems(moved)).toEqual(gfmItems(editor ?? ""));
  });
}

// On the first line of an item's words below a marker line that holds none of them, the item's
// words start where GFM reads them: past a box only where GFM reads it as the item's task's box
// there, and at a box it reads as words, after a blank after the marker or past the content
// column. An end in that line's indent, or in a task's box, stands at those words, as the editor
// has no place before them. So a selection over that line touches the item, and the key moves it
// as the editor does, in every holder; from the marker line's end and over a task's box, as before.
// `typed` is the editor's text once `Z` is typed over the selection its own key leaves.
for (const [before, from, to, outdent, after, typed] of [
  ["- a\n- \n  [x] q", 9, 13, false, "- a\n  - \\[x] q", "* a\n  * Zq"],
  ["- a\n- \n  [x] q", 7, 9, false, "- a\n  - \\[x] q", "* a\n  * Z\\[x] q"],
  ["- a\n- \n  [X] q", 9, 13, false, "- a\n  - \\[X] q", "* a\n  * Zq"],
  ["- a\n- \n  [\t] q", 9, 13, false, "- a\n  - [\t] q", "* a\n  * Zq"],
  ["1. a\n2. \n   [x] q", 11, 15, false, "1. a\n   1. \\[x] q", "1. a\n   1. Z q"],
  ["> - a\n> - \n>   [x] q", 15, 19, false, "> - a\n>   - \\[x] q", "> * a\n>   * Zq"],
  [
    "[^1]: - a\n    - \n      [x] q",
    23,
    27,
    false,
    "[^1]: - a\n      - \\[x] q",
    "[^1]: * a\n      * Zq",
  ],
  ["- a\n  - b\n  - \n    [x] q", 19, 23, true, "- a\n  - b\n- \n  [x] q", "* a\n  * b\n* Zq"],
  ["- a\n- \n  [x] q\n- c", 9, 13, false, "- a\n  - \\[x] q\n- c", "* a\n  * Zq\n* c"],
  ["- a\n- b\n- \n  [x] q", 4, 17, false, "- a\n  - b\n  - \n    [x] q", "* a\n  * Zq"],
  ["- a\n- \n  q", 7, 8, false, "- a\n  - q", "* a\n  * Zq"],
  ["- a\n-\n  q", 6, 8, false, "- a\n  - q", "* a\n  * Zq"],
  ["- a\n  - b\n  -\n    q", 14, 16, true, "- a\n  - b\n- \n  q", "* a\n  * b\n* Zq"],
  ["- a\n-\n   [ ] q", 6, 10, false, "- a\n  - \\[ ] q", "* a\n  * Z ] q"],
  ["- a\n- \n  q", 6, 9, false, "- a\n  - q", "* a\n  * Zq"],
  ["- a\n-\n  [x] q", 6, 13, false, "- a\n  - [x] q", "* a\n  * [x] Z"],
  ["- a\n- [x] q", 4, 9, false, "- a\n  - [x] q", "* a\n  * [x] Zq"],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} over the first line of words below a marker line moves their item: ${JSON.stringify(before)} from ${from} to ${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    const over = `${moved.slice(0, edit.map(from))}Z${moved.slice(edit.map(to))}`;
    expect(gfmItems(over)).toEqual(gfmItems(typed));
  });
}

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
    expect([edit.map(from), edit.map(to)]).toEqual(ends);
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
