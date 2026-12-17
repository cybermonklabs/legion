/**
 * Tab and Shift+Tab over a selection move every list item it touches, as the Proof editor moves
 * them: the moves, the number Tab opens a sublist at, a bare nested marker, and the editor's
 * block limit. Where a selection's ends stand is `textarea-list-tab-selection-ends.test.ts`.
 */

import { expect, test } from "bun:test";
import { maxBlockNesting } from "@legion/proof-editor/block-nesting";

import { gfmItems, type MarkdownItems, markdownItems } from "../../__tests__/markdown-list-items";
import { editMade } from "./textarea-list-edits";
import { expectMarked, itemDepth, markedBox } from "./textarea-list-fixture";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";

/** A key and what the list is after it: its items as `markdownItems` reads them, or `unchanged`
 *  where the selection touches items none of which can move, so the key is taken with no edit. */
type Press = readonly [outdent: boolean, after: MarkdownItems | "unchanged"];

// Tab and Shift+Tab over a selection move every list item it touches, as the Proof editor moves
// the same list and selection. Tab leaves a list's first item and moves the touched items after
// it under the item before them. Shift+Tab leaves an item in no other item, and lifts touched
// nested items out to just after their parent, the parent's later items becoming children of the
// last item lifted. A moved item's children move with it. Each row selects from its first word
// to the end of its last and presses its keys in turn: each key is taken, and the same words
// stay selected.
for (const { text, first, last, presses } of [
  {
    first: "Two",
    last: "Three",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
          ["Three", "One"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
          ["Three", null],
        ],
      ],
    ],
    text: "- One\n- Two\n- Three",
  },
  {
    first: "One",
    last: "Three",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
          ["Three", "One"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
          ["Three", null],
        ],
      ],
    ],
    text: "- One\n- Two\n- Three",
  },
  {
    first: "One",
    last: "One",
    presses: [
      [false, "unchanged"],
      [true, "unchanged"],
    ],
    text: "- One\n- Two\n- Three",
  },
  {
    first: "Two",
    last: "Three",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
          ["Three", "One"],
          ["Four", "Three"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
          ["Three", null],
          ["Four", "Three"],
        ],
      ],
    ],
    text: "- One\n  - Two\n- Three\n  - Four",
  },
  {
    first: "Intro",
    last: "Two",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
        ],
      ],
    ],
    text: "Intro\n\n- One\n- Two",
  },
  {
    first: "B",
    last: "D",
    presses: [
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", null],
          ["D", "C"],
        ],
      ],
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
          ["D", null],
        ],
      ],
    ],
    text: "- A\n- B\n\nText\n\n- C\n- D",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", "A"],
        ],
      ],
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
        ],
      ],
    ],
    text: "1. A\n2. B\n3. C",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
          ["D", "C"],
        ],
      ],
    ],
    text: "- A\n  - B\n  - C\n  - D",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
        ],
      ],
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", "A"],
        ],
      ],
    ],
    text: "- A\n  - B\n- C",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", "B"],
          ["D", null],
        ],
      ],
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", "B"],
          ["D", null],
        ],
      ],
    ],
    text: "- A\n- B\n  - C\n- D",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["Own", "B"],
          ["C", null],
          ["D", "C"],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n  - B\n    - Own\n  - C\n  - D\n- Tail",
  },
  {
    first: "B",
    last: "B",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["Own", "B"],
          ["C", "B"],
          ["D", "B"],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n  - B\n    - Own\n  - C\n  - D\n- Tail",
  },
  {
    first: "Alpha",
    last: "Alpha",
    presses: [
      [false, "unchanged"],
      [
        true,
        [
          ["A", null],
          ["", null],
          ["Alpha", null],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n- - Alpha\n- Tail",
  },
  {
    first: "Beta",
    last: "Beta",
    presses: [
      [
        false,
        [
          ["", null],
          ["Alpha", ""],
          ["Beta", "Alpha"],
          ["Tail", ""],
        ],
      ],
      [
        true,
        [
          ["", null],
          ["Alpha", ""],
          ["Beta", ""],
          ["Tail", ""],
        ],
      ],
    ],
    text: "- - Alpha\n  - Beta\n  - Tail",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        false,
        [
          ["", null],
          ["Alpha", ""],
          ["Bravo", "Alpha"],
          ["Charlie", ""],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - Alpha\n  > - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Bravo",
    last: "Charlie",
    presses: [
      [
        false,
        [
          ["", null],
          ["Alpha", ""],
          ["Bravo", "Alpha"],
          ["Charlie", "Alpha"],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - Alpha\n  > - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        false,
        [
          ["", null],
          ["", ""],
          ["Alpha", ""],
          ["Bravo", "Alpha"],
          ["Charlie", ""],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - - Alpha\n  >   - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        true,
        [
          ["", null],
          ["", ""],
          ["Alpha", ""],
          ["Bravo", ""],
          ["Charlie", ""],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - - Alpha\n  >   - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        true,
        [
          ["", null],
          ["Alpha", null],
          ["Bravo", null],
          ["Charlie", "Bravo"],
          ["Delta", null],
        ],
      ],
    ],
    text: "> - - Alpha\n>   - Bravo\n>   - Charlie\n> - Delta",
  },
  {
    first: "Bravo",
    last: "Charlie",
    presses: [
      [
        false,
        [
          ["Alpha", null],
          ["Bravo", "Alpha"],
          ["Charlie", "Alpha"],
          ["Delta", null],
        ],
      ],
    ],
    text: "> - Alpha\n > - Bravo\n> - Charlie\n> - Delta",
  },
  {
    first: "Bravo",
    last: "Charlie",
    presses: [
      [
        true,
        [
          ["Alpha", null],
          ["Bravo", null],
          ["[ ] Charlie", null],
          ["Delta", null],
        ],
      ],
    ],
    text: "- Alpha\n  1. Bravo\n  - [ ] Charlie\n- Delta",
  },
  {
    first: "Alpha",
    last: "Alpha",
    presses: [
      [false, "unchanged"],
      [
        true,
        [
          ["A", null],
          ["", null],
          ["Alpha", null],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n- 1. Alpha\n- Tail",
  },
  {
    first: "Alpha",
    last: "Alpha",
    presses: [
      [
        true,
        [
          ["A", null],
          ["", null],
          ["Alpha", null],
          ["Tail", null],
        ],
      ],
    ],
    text: "1. A\n2. - Alpha\n3. Tail",
  },
  {
    first: "A",
    last: "Alpha",
    presses: [
      [
        true,
        [
          ["A", null],
          ["", null],
          ["Alpha", null],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n- - Alpha\n- Tail",
  },
] satisfies readonly { first: string; last: string; presses: readonly Press[]; text: string }[]) {
  test(`selection moves as in the editor: ${JSON.stringify(text)} ${first}..${last}`, () => {
    let before: string = text;
    let from = text.indexOf(first);
    let to = text.indexOf(last, from) + last.length;
    for (const [outdent, after] of presses) {
      const edit = listSelectionTabEdit(before, from, to, outdent);
      expect(edit).toBeDefined();
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = editMade(before, edit);
      if (after === "unchanged") {
        expect([edit.start, edit.end, edit.replacement]).toEqual([from, from, ""]);
        expect(moved).toBe(before);
      } else expect(markdownItems(moved)).toEqual(after);
      from = edit.map(from);
      to = edit.map(to);
      expect(moved.slice(from, to)).toStartWith(first);
      expect(moved.slice(from, to)).toEndWith(last);
      before = moved;
    }
  });
}

// Tab over numbered items under an item with no numbered sublist opens one at 1. An empty item
// there cannot interrupt the item's paragraph and becomes more of its words, so the next item
// opens the list at 1 too; an item that opens with a bullet, `1. - `, can interrupt it and opens
// the list, so the next item joins it and keeps its number. The rows pin the numbering, read with
// GFM: until words are typed, GFM reads the moved empty items under Alpha's words otherwise than
// the editor, which writes a blank line before them.
for (const [before, after, items] of [
  [
    "1. Alpha\n2. - \n3. Charlie",
    "1. Alpha\n   1. - \n   3. Charlie",
    [
      ["Alpha", null, 1, null],
      ["-", "Alpha", 2, null],
      ["Charlie", "Alpha", 2, null],
    ],
  ],
  [
    "1. Alpha\n2. \n3. Charlie",
    "1. Alpha\n   1. \n   1. Charlie",
    [
      ["Alpha\n1.", null, 1, null],
      ["Charlie", "Alpha\n1.", 2, null],
    ],
  ],
] as const) {
  test(`Tab over numbered items opens their list where the first can interrupt the paragraph: ${JSON.stringify(before)}`, () => {
    const edit = listSelectionTabEdit(before, before.indexOf("2."), before.length, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = editMade(before, edit);
    expect(moved).toBe(after);
    expect(gfmItems(moved)).toEqual(items);
  });
}

// A bare marker nested on the line after its parent's words is no list item to CommonMark, but a
// selection over it moves it as the caret does (`listTabEdit`), and keeps the same text selected.
// Its end at the empty item's one place, past the bare marker, gets the space after the marker,
// as a caret there does, and goes past it.
test("a selection moves a bare nested marker as the caret does", () => {
  const flat = "- Parent\n-";
  const nested = "- Parent\n  -";
  for (const [before, outdent, after] of [
    [flat, false, `${nested} `],
    [nested, true, `${flat} `],
  ] as const) {
    const edit = listSelectionTabEdit(before, before.indexOf("Parent"), before.length, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(editMade(before, edit)).toBe(after);
    expect([edit.map(before.indexOf("Parent")), edit.map(before.length)]).toEqual([
      after.indexOf("Parent"),
      after.length,
    ]);
  }
});

// A line of markers alone under an item's words reads as an empty item of that item, whichever
// marker it holds: `+` or `*` under a `-` item, `1.` under a bullet, `1)` under `1.`. A selection
// that reaches it touches that empty item, so Shift+Tab lifts it beside its parent, also where the
// selection starts in the parent's words, which stays at the first level, and Tab leaves it, as
// the first item of its list. An item under that empty item stands in it, and a selection in its
// words lifts it beside the empty item, one level. `|` marks the selection's ends, before and
// after the key.
for (const [key, before, after, items] of [
  [
    "Shift+Tab",
    "- |Alpha\n  +|\n- Charlie",
    "- |Alpha\n- |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- |Alpha\n  +\n- Charlie|",
    "- |Alpha\n- \n- Charlie|",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- |Alpha\n  *|\n- Charlie",
    "- |Alpha\n- |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- |Alpha\n  1.|\n- Charlie",
    "- |Alpha\n- |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. |Alpha\n   1)\n2. Charlie|",
    "1. |Alpha\n2. \n2. Charlie|",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. |Alpha\n   +\n2. Charlie|",
    "1. |Alpha\n2. \n2. Charlie|",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- [ ] |Alpha\n  +\n- [x] Charlie|",
    "- [ ] |Alpha\n- \n- [x] Charlie|",
    [
      ["Alpha", null, 1, false],
      ["", null, 1, null],
      ["Charlie", null, 1, true],
    ],
  ],
  [
    "Shift+Tab",
    "> - |Alpha\n>   +|\n> - Charlie",
    "> - |Alpha\n> - |\n> - Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Alpha\n  - Bravo\n    |+|\n- Charlie",
    "- Alpha\n  - Bravo\n  - |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["Bravo", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zulu\n- Alpha\n  |+|\n- Charlie",
    "- Zulu\n- Alpha\n  |+|\n- Charlie",
    [
      ["Zulu", null, 1, null],
      ["Alpha\n+", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Alpha\n  -\n    - |Bravo|",
    "- Alpha\n  -\n  - |Bravo|",
    [
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ],
  ],
] as const) {
  test(`${key} over a marker-only line under an item's words, or an item in it, moves that item: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const [from, to] = [field.selectionStart, field.selectionEnd];
    const edit = listSelectionTabEdit(field.value, from, to, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = editMade(field.value, edit);
    field.setSelectionRange(edit.map(from), edit.map(to));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual(items);
  });
}

// A selection over an item whose marker line holds nothing but its marker, and a task's box, with
// its words on the lines under it, moves it as the caret does (`listTabEdit`): where Tab, or
// Shift+Tab on the item before it, puts it right under an item's words, its first line of words
// goes on its marker line, as the Proof editor stores `* Zero\n  * more even\n* Bravo`, and a
// sublist's first line as `* Zero\n  * * kid\n* Bravo`. An end before the words on the marker line
// ends at their start, before the inner marker for a sublist, and an end in the words stays on
// the same characters. GFM reads the box's item with the line break the editor holds as a space.
// `|` marks the selection's ends, before and after the key.
for (const [key, before, after, items] of [
  [
    "Tab",
    "- Zero\n|- \n  more\n  ev|en\n- Bravo",
    "- Zero\n  - |more\n    ev|en\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n|- \n  more|\n  even\n- Bravo",
    "- Zero\n  - |more|\n    even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n|-\n  mo|re\n- Bravo",
    "- Zero\n  - |mo|re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "1. Zero\n|2. \n   mo|re\n3. Bravo",
    "1. Zero\n   1. |mo|re\n3. Bravo",
    [
      ["Zero", null, 1, null],
      ["more", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- [ ] Zero\n|- [x] \n  mo|re\n- [ ] Bravo",
    "- [ ] Zero\n  - [x] |mo|re\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["more", "Zero", 2, true],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Tab",
    "- Zero\n|- \n  - ki|d\n- Bravo",
    "- Zero\n  - |- ki|d\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["", "Zero", 2, null],
      ["kid", "", 3, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zero\n  - |Alpha|\n  - \n    more\n- Bravo",
    "- Zero\n- |Alpha|\n  - more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", "Alpha", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
] as const) {
  test(`${key} over an item it puts under words writes its words on its marker line: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const [from, to] = [field.selectionStart, field.selectionEnd];
    const edit = listSelectionTabEdit(field.value, from, to, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = editMade(field.value, edit);
    field.setSelectionRange(edit.map(from), edit.map(to));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual(items);
  });
}

// Lists, items and quotes count toward the editor's shared block limit. Tab may reach the limit,
// but not cross it, including when only a descendant would cross it or no parent item exists.
for (const [levels, child, quotes, moves] of [
  [maxBlockNesting / 2 - 1, false, 0, true],
  [maxBlockNesting / 2 - 1, true, 0, false],
  [maxBlockNesting / 2, false, 0, false],
  [maxBlockNesting / 2 - 1, false, 2, false],
  [maxBlockNesting / 2 - 2, true, 2, false],
  [1, false, maxBlockNesting - 2, false],
  [1, false, maxBlockNesting - 4, true],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Tab nesting: ${levels} levels, child ${child}, ${quotes} quotes`, () => {
      const prefix = "> ".repeat(quotes);
      const lines = Array.from(
        { length: levels },
        (_, index) => `${prefix}${"  ".repeat(index)}- Level${index}`
      );
      lines.push(`${prefix}${"  ".repeat(levels - 1)}- Target`);
      if (child) lines.push(`${prefix}${"  ".repeat(levels)}- Child`);
      const before = lines.join("\n");
      const from = before.indexOf("Target");
      const to = from + "Target".length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from + 3, false)
          : listSelectionTabEdit(before, from, to, false);
      if (edit === undefined) throw new Error("The key was not taken");
      const after = editMade(before, edit);
      expect(itemDepth(after, "Target")).toBe(levels + Number(moves));
      if (child) expect(itemDepth(after, "Child")).toBe(levels + 1);
      if (moves)
        expect(after).toBe(
          `${lines.slice(0, -1).join("\n")}\n${prefix}${"  ".repeat(levels)}- Target`
        );
      else expect(after).toBe(before);
      expect(after.slice(edit.map(from), edit.map(to))).toBe("Target");
      expect(edit.map(from + 3)).toBe(after.indexOf("Target") + 3);

      const lift =
        mode === "caret"
          ? listTabEdit(before, from + 3, true)
          : listSelectionTabEdit(before, from, to, true);
      if (lift === undefined) throw new Error("The lift key was not taken");
      const lifted = editMade(before, lift);
      const liftedLines = lines.slice(0, levels);
      liftedLines.push(`${prefix}${"  ".repeat(Math.max(0, levels - 2))}- Target`);
      if (child) liftedLines.push(`${prefix}${"  ".repeat(levels - 1)}- Child`);
      expect(lifted).toBe(liftedLines.join("\n"));
      expect(itemDepth(lifted, "Target")).toBe(Math.max(1, levels - 1));
      if (child) expect(itemDepth(lifted, "Child")).toBe(levels);
      expect(lift.map(from + 3)).toBe(lifted.indexOf("Target") + 3);
      expect(lifted.slice(lift.map(from), lift.map(to))).toBe("Target");
    });
  }
}
