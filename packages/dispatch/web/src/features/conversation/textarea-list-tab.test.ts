import { expect, test } from "bun:test";
import { maxBlockNesting } from "@legion/proof-editor/block-nesting";

import { type GfmItem, gfmItems } from "../../__tests__/markdown-list-items";
import { listTabEdit, textareaListKey } from "./textarea-list-tab";
import { applyEdit, applyListKey, itemDepth, itemRuns } from "./textarea-list-tab-fixture";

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
    "10. Parent\n- Target\n  - Descendant\n11. Tail",
    true,
  ],
  [
    "- Parent\n  - Before\n  - Target\n    more\n- Tail",
    "- Parent\n  - Before\n- Target\n  more\n- Tail",
    true,
  ],
] as const) {
  test(`moves only the item subtree: ${JSON.stringify(before)}`, () => {
    const caret = before.indexOf("Target") + 3;
    const edit = listTabEdit(before, caret, outdent);
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No list edit");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(after.indexOf("Target") + 3);
  });
}

test("indent preserves the selected text through a following sibling", () => {
  const before = "- Before\n- Target\n- Tail";
  const edit = listTabEdit(before, 14, false);
  expect(edit).toBeDefined();
  if (edit === undefined) throw new Error("No list edit");
  const after = applyEdit(before, edit);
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
    const after = applyEdit(before, edit);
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

for (const state of ["readOnly", "disabled", "held", "composing", "keyCode229"] as const) {
  test(`leaves ${state} input alone`, () => {
    const field = document.createElement("textarea");
    field.value = "- Before\n- Target";
    field.setSelectionRange(field.value.length, field.value.length);
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
    }
    const event = new KeyboardEvent("keydown", {
      cancelable: true,
      isComposing: state === "composing",
      key: "Tab",
      keyCode: state === "keyCode229" ? 229 : 9,
    });
    expect(textareaListKey(event, field)).toBe(false);
    expect(event.defaultPrevented).toBe(false);
    expect(field.value).toBe("- Before\n- Target");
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
// them. Shift+Tab still finds the item, so the focus stays in the box, and outdents it. An outdent
// keeps the item's number, as it does for a marker with a space, and `1.` after `1.` is the next
// item of the same list.
for (const [before, nested, outdented] of [
  ["- Parent\n-", "- Parent\n  -", "- Parent\n-"],
  ["* Parent\n*", "* Parent\n  *", "* Parent\n*"],
  ["1. Parent\n2.", "1. Parent\n   1.", "1. Parent\n1."],
] as const) {
  test(`Tab nests a bare marker and Shift+Tab outdents it: ${JSON.stringify(before)}`, () => {
    expect(applyListKey(before, before.length, false)).toBe(nested);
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

// The document editor's caret is always in an item's words: it has no place in the line's indent,
// quote prefix, marker, padding or task box. A caret there ends at the start of the item's words
// after the key, as the editor's does, so the words typed next go into the item. That holds where
// the key is taken with no change too: only the caret moves. An item with no words has one place,
// after its marker, padding and box. A caret already at the words stays on the same characters.
for (const { before, caret, outdent, after, place, typed } of [
  {
    after: "- Alpha\n  - Bravo",
    before: "- Alpha\n- Bravo",
    caret: 8,
    outdent: false,
    place: 12,
    typed: [
      ["Alpha", null, 1, null],
      ["TypedBravo", "Alpha", 2, null],
    ],
  },
  {
    after: "- Alpha\n  - Bravo",
    before: "- Alpha\n- Bravo",
    caret: 9,
    outdent: false,
    place: 12,
    typed: [
      ["Alpha", null, 1, null],
      ["TypedBravo", "Alpha", 2, null],
    ],
  },
  {
    after: "- Alpha\n  - Bravo",
    before: "- Alpha\n- Bravo",
    caret: 10,
    outdent: false,
    place: 12,
    typed: [
      ["Alpha", null, 1, null],
      ["TypedBravo", "Alpha", 2, null],
    ],
  },
  {
    after: "- Alpha\n- Bravo",
    before: "- Alpha\n  - Bravo",
    caret: 8,
    outdent: true,
    place: 10,
    typed: [
      ["Alpha", null, 1, null],
      ["TypedBravo", null, 1, null],
    ],
  },
  {
    after: "- Alpha\n- Bravo",
    before: "- Alpha\n  - Bravo",
    caret: 9,
    outdent: true,
    place: 10,
    typed: [
      ["Alpha", null, 1, null],
      ["TypedBravo", null, 1, null],
    ],
  },
  {
    after: "- [ ] Alpha\n  - [x] Bravo",
    before: "- [ ] Alpha\n- [x] Bravo",
    caret: 15,
    outdent: false,
    place: 20,
    typed: [
      ["Alpha", null, 1, false],
      ["TypedBravo", "Alpha", 2, true],
    ],
  },
  {
    after: "> - Alpha\n>   - Bravo",
    before: "> - Alpha\n> - Bravo",
    caret: 10,
    outdent: false,
    place: 16,
    typed: [
      ["Alpha", null, 1, null],
      ["TypedBravo", "Alpha", 2, null],
    ],
  },
  {
    after: "- Alpha\n- Bravo",
    before: "- Alpha\n- Bravo",
    caret: 0,
    outdent: false,
    place: 2,
    typed: [
      ["TypedAlpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  },
  {
    after: "- Alpha\n- Bravo",
    before: "- Alpha\n- Bravo",
    caret: 9,
    outdent: true,
    place: 10,
    typed: [
      ["Alpha", null, 1, null],
      ["TypedBravo", null, 1, null],
    ],
  },
  {
    after: "- Alpha\n  - ",
    before: "- Alpha\n- ",
    caret: 8,
    outdent: false,
    place: 12,
    typed: [
      ["Alpha", null, 1, null],
      ["Typed", "Alpha", 2, null],
    ],
  },
] satisfies readonly {
  readonly before: string;
  readonly caret: number;
  readonly outdent: boolean;
  readonly after: string;
  readonly place: number;
  readonly typed: readonly GfmItem[];
}[]) {
  test(`${outdent ? "Shift+Tab" : "Tab"} with the caret at ${caret} ends at the item's words: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(edit.map(caret)).toBe(place);
    expect(gfmItems(`${moved.slice(0, place)}Typed${moved.slice(place)}`)).toEqual(typed);
  });
}

// Where an item's words open with strong, emphasis, strikethrough, a link or a full reference link
// `[words][label]`, the editor's caret at their start takes that mark, so the words typed there
// join it; it does not take a code span's. A caret the key puts at the start of the words, and one
// inside the opening delimiters of the mark they open with, end past the opening delimiters of
// those marks, and before a code span's backtick, also where the key moves nothing.
for (const [before, caret, outdent, after, place, typed] of [
  [
    "- Alpha\n- **Bravo**",
    8,
    false,
    "- Alpha\n  - **Bravo**",
    14,
    [
      [null, [["Alpha", ""]]],
      [null, [["TypedBravo", "strong"]]],
    ],
  ],
  [
    "- Alpha\n- *Bravo*",
    9,
    false,
    "- Alpha\n  - *Bravo*",
    13,
    [
      [null, [["Alpha", ""]]],
      [null, [["TypedBravo", "emphasis"]]],
    ],
  ],
  [
    "- Alpha\n- ~~Bravo~~",
    10,
    false,
    "- Alpha\n  - ~~Bravo~~",
    14,
    [
      [null, [["Alpha", ""]]],
      [null, [["TypedBravo", "delete"]]],
    ],
  ],
  [
    "- Alpha\n- [Bravo](https://example.com)",
    8,
    false,
    "- Alpha\n  - [Bravo](https://example.com)",
    13,
    [
      [null, [["Alpha", ""]]],
      [null, [["TypedBravo", "link https://example.com"]]],
    ],
  ],
  [
    "- Alpha\n- `Bravo`",
    8,
    false,
    "- Alpha\n  - `Bravo`",
    12,
    [
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Typed", ""],
          ["Bravo", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- Alpha\n  - **Bravo**",
    8,
    true,
    "- Alpha\n- **Bravo**",
    12,
    [
      [null, [["Alpha", ""]]],
      [null, [["TypedBravo", "strong"]]],
    ],
  ],
  ["- **Bravo**", 0, false, "- **Bravo**", 4, [[null, [["TypedBravo", "strong"]]]]],
  [
    "- Alpha\n- **Bravo**",
    11,
    false,
    "- Alpha\n  - **Bravo**",
    14,
    [
      [null, [["Alpha", ""]]],
      [null, [["TypedBravo", "strong"]]],
    ],
  ],
  [
    "- Alpha\n- ~~Bravo~~",
    11,
    false,
    "- Alpha\n  - ~~Bravo~~",
    14,
    [
      [null, [["Alpha", ""]]],
      [null, [["TypedBravo", "delete"]]],
    ],
  ],
  [
    "- Alpha\n  - **Bravo**",
    13,
    true,
    "- Alpha\n- **Bravo**",
    12,
    [
      [null, [["Alpha", ""]]],
      [null, [["TypedBravo", "strong"]]],
    ],
  ],
  [
    "- Alpha\n- [ref text][r]\n\n[r]: https://example.com",
    8,
    false,
    "- Alpha\n  - [ref text][r]\n\n[r]: https://example.com",
    13,
    [
      [null, [["Alpha", ""]]],
      [null, [["Typedref text", "linkReference"]]],
    ],
  ],
  [
    "- [ref text][r]\n\n[r]: https://example.com",
    0,
    false,
    "- [ref text][r]\n\n[r]: https://example.com",
    3,
    [[null, [["Typedref text", "linkReference"]]]],
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} with the caret at ${caret} ends past the opening delimiters of the item's words: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(edit.map(caret)).toBe(place);
    expect(itemRuns(`${moved.slice(0, place)}Typed${moved.slice(place)}`)).toEqual(typed);
  });
}

// A full reference link is a mark over its words, as a link `[words](address)` is: a caret inside
// its words stays there after the key, and the words typed there join the link, as the editor's
// do, while its label stays.
test("Tab keeps a caret inside a full reference link's words", () => {
  const before = "- Alpha\n- [ref text][r]\n\n[r]: https://example.com";
  const edit = listTabEdit(before, 12, false);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(before, edit);
  expect(moved).toBe("- Alpha\n  - [ref text][r]\n\n[r]: https://example.com");
  expect(edit.map(12)).toBe(14);
  expect(itemRuns(`${moved.slice(0, 14)}Zed${moved.slice(14)}`)).toEqual([
    [null, [["Alpha", ""]]],
    [null, [["rZedef text", "linkReference"]]],
  ]);
});

// The words of a collapsed `[words][]` or shortcut `[words]` reference link are its label, and
// words typed into them would make a label that no definition matches. So a caret the key puts at
// the start of such words stays before the `[`, and the words typed there stand outside the link,
// where the editor's join it.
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
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(edit.map(8)).toBe(12);
    expect(itemRuns(`${moved.slice(0, 12)}Zed${moved.slice(12)}`)).toEqual([
      [null, [["Alpha", ""]]],
      [
        null,
        [
          ["Zed", ""],
          ["ref text", "linkReference"],
        ],
      ],
    ]);
  });
}

// The editor has no place inside a picture, an inline HTML tag, an escape or a character
// reference, and the box keeps an autolink, a bare web address, a collapsed or shortcut reference
// link, and a code span whose split there would change its code whole too, as one unit. A caret
// inside one ends at its nearer edge after the key, before it where both are as near, as in an
// escape, also where the key moves nothing.
for (const [before, caret, after, place] of [
  [
    "- Alpha\n- a ![alt](https://example.com/a.png) c",
    17,
    "- Alpha\n  - a ![alt](https://example.com/a.png) c",
    14,
  ],
  [
    "- Alpha\n- a ![alt](https://example.com/a.png) c",
    40,
    "- Alpha\n  - a ![alt](https://example.com/a.png) c",
    47,
  ],
  ["- a ![alt](https://example.com/a.png) c", 7, "- a ![alt](https://example.com/a.png) c", 4],
  ["- Alpha\n- a <b>bold</b>", 14, "- Alpha\n  - a <b>bold</b>", 17],
  ["- Alpha\n- a <https://example.com>", 15, "- Alpha\n  - a <https://example.com>", 14],
  ["- Alpha\n- a https://example.com", 25, "- Alpha\n  - a https://example.com", 33],
  [
    "- Alpha\n- [link][]\n\n[link]: https://example.com",
    12,
    "- Alpha\n  - [link][]\n\n[link]: https://example.com",
    12,
  ],
  ["- Alpha\n- a \\*b", 13, "- Alpha\n  - a \\*b", 14],
  ["- Alpha\n- a ``x`y``", 15, "- Alpha\n  - a ``x`y``", 14],
  ["- Alpha\n- x &amp; z", 16, "- Alpha\n  - x &amp; z", 19],
  ["- Alpha\n- x &#123; z", 15, "- Alpha\n  - x &#123; z", 14],
  ["- Alpha\n- x &#x7B; z", 16, "- Alpha\n  - x &#x7B; z", 20],
] as const) {
  test(`Tab with the caret at ${caret} inside a unit ends at its nearer edge: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(place);
  });
}

// A name HTML does not know makes no character reference, so `&foo;` is five characters of the
// words, and a caret inside it stays where it stands.
test("Tab keeps a caret inside an unknown name after `&`", () => {
  const edit = listTabEdit("- Alpha\n- x &foo; z", 14, false);
  if (edit === undefined) throw new Error("The key was not taken");
  expect(applyEdit("- Alpha\n- x &foo; z", edit)).toBe("- Alpha\n  - x &foo; z");
  expect(edit.map(14)).toBe(16);
});

// On a line of two markers, a caret past the place after the first marker stands in the inner
// item, as the editor's does, and the keys move that item. It is the first item of its list, so
// Tab moves nothing, and Shift+Tab lifts it out after the item it stood in, which is left empty,
// with the items after it in its list as its children. An item after it moves by it.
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
    "1. One\n2.\n- Bravo",
    12,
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
    "1.\n- Bravo",
    5,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- 1. Bravo",
    5,
    true,
    "-\n1. Bravo",
    5,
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
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(edit.map(caret)).toBe(place);
    expect(gfmItems(moved)).toEqual(items);
  });
}

// At the nesting limit Tab is taken with no change, and a caret at the item's line start still
// ends at the start of its words.
test("Tab at the nesting limit moves a caret at the line start to the item's words", () => {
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
  expect(edit.map(caret)).toBe(before.indexOf("Target"));
});

// The box makes a key's edit with one native insertText, so one undo takes it back, and then puts
// a caret that stood before the item's words at their start, past the opening delimiters of a
// mark they open with, and one inside a unit of the words at its nearer edge. A key taken with no
// change makes no command, so it adds no undo step, and moves only the caret.
for (const { before, caret, after, commands, place } of [
  {
    after: "- Alpha\n  - Bravo",
    before: "- Alpha\n- Bravo",
    caret: 8,
    commands: [["insertText", "  - Bravo"]],
    place: 12,
  },
  { after: "- Alpha\n- Bravo", before: "- Alpha\n- Bravo", caret: 0, commands: [], place: 2 },
  { after: "- **Bravo**", before: "- **Bravo**", caret: 0, commands: [], place: 4 },
  {
    after: "- a ![alt](https://example.com/a.png) c",
    before: "- a ![alt](https://example.com/a.png) c",
    caret: 7,
    commands: [],
    place: 4,
  },
] as const) {
  test(`the box puts a caret at ${caret} where the editor's caret stands: ${JSON.stringify(before)}`, () => {
    const field = document.createElement("textarea");
    field.value = before;
    field.setSelectionRange(caret, caret);
    const made: (readonly [string, string])[] = [];
    const original = document.execCommand;
    // happy-dom has no execCommand. This one does what the browser's insertText does with the
    // text: it takes the selection's place, and the caret goes after it.
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: (command: string, _showUi: boolean, value: string) => {
        made.push([command, value]);
        field.setRangeText(value, field.selectionStart, field.selectionEnd, "end");
        return true;
      },
    });
    try {
      const event = new KeyboardEvent("keydown", { cancelable: true, key: "Tab", keyCode: 9 });
      expect(textareaListKey(event, field)).toBe(true);
      expect(event.defaultPrevented).toBe(true);
      expect(made).toEqual([...commands]);
      expect(field.value).toBe(after);
      expect([field.selectionStart, field.selectionEnd]).toEqual([place, place]);
    } finally {
      Object.defineProperty(document, "execCommand", { configurable: true, value: original });
    }
  });
}
