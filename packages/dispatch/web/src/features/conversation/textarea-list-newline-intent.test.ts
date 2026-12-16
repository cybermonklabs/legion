/**
 * The newline key's one edit contract (`checkedNewline`): it judges a plan by the intent the plan
 * names, for the box and for Dispatch's readers, and writes the first of its four forms that
 * passes, or changes nothing where none does.
 */

import { expect, test } from "bun:test";

import { blockWords, firstItem, gfmItems, gfmTree } from "../../__tests__/markdown-list-items";
import type { SourceEdit } from "./textarea-list-edits";
import { applyNewlineEdit, pressedNewline, typeZed } from "./textarea-list-fixture";
import type { NewlinePlan } from "./textarea-list-newline-contract";
import { checkedNewline } from "./textarea-list-newline-intent";

test("the newline contract discovers the supplied run the lifted item left", () => {
  const text = "* Alpha\n  * \n  * ";
  const plan: NewlinePlan = {
    caret: 15,
    edits: [{ end: 15, start: 13, text: "" }],
    intent: { item: 15, kind: "lift", moved: [{ at: 15, to: { item: 0, kind: "beside" } }] },
  };
  const edited = applyNewlineEdit(text, checkedNewline(text, plan, 13));
  expect(edited).toEqual({ caret: 16, text: "* Alpha\n\n  * \n* " });
  expect(gfmItems(edited.text)).toEqual([
    ["Alpha", null, 1, null],
    ["", "Alpha", 2, null],
    ["", null, 1, null],
  ]);
});

/** A plan that splits the item whose marker starts at `item` at the end of its words, which start
 *  at `words` and end at `cut`, with `edits` that leave the new item's marker line bare, and
 *  leaves the caret at `caret`. */
function endSplit(
  item: number,
  words: number,
  cut: number,
  edits: readonly SourceEdit[],
  caret: number
): NewlinePlan {
  return {
    caret,
    edits,
    intent: { bare: true, box: false, cut, item, kind: "split", lead: 0, start: false, words },
  };
}

// The contract judges a plan by the intent it names, not by whether the box and Dispatch read the
// result alike: a plan that splits `a` writes, also where the new item takes the split item's
// child. A later item that a bare new marker line would take in is a refusal, and the key changes
// nothing. A plan that writes a line outside the affected items fails in every form and is no
// refusal the contract names, so the contract throws rather than change nothing. Each plan is
// judged with the caret before the key at its cut, the end of `a`, which the contract compares
// with that cut.
for (const [name, text, plan, outcome] of [
  [
    "a new empty item",
    "- a\n- b",
    endSplit(0, 2, 3, [{ end: 3, start: 3, text: "\n- " }], 6),
    { caret: 6, text: "- a\n- \n- b" },
  ],
  [
    "the split item's child moved into the new item",
    "- a\n  - b",
    endSplit(0, 2, 3, [{ end: 3, start: 3, text: "\n- " }], 6),
    { caret: 6, text: "- a\n- \n  - b" },
  ],
  [
    "an intentionally transferred internal child's words changed",
    "- a\n  - b",
    endSplit(
      0,
      2,
      3,
      [
        { end: 3, start: 3, text: "\n- " },
        { end: 9, start: 8, text: "c" },
      ],
      6
    ),
    "throws",
  ],
  [
    "a later sibling taken into the new item",
    "-  a\n  - b",
    endSplit(0, 3, 4, [{ end: 4, start: 4, text: "\n- " }], 7),
    "unchanged",
  ],
  [
    "a later item's words changed",
    "- a\n- b",
    endSplit(
      0,
      2,
      3,
      [
        { end: 3, start: 3, text: "\n- " },
        { end: 7, start: 6, text: "c" },
      ],
      6
    ),
    "throws",
  ],
  [
    "a later item made a heading",
    "- a\n- b",
    endSplit(
      0,
      2,
      3,
      [
        { end: 3, start: 3, text: "\n- " },
        { end: 7, start: 6, text: "# b" },
      ],
      6
    ),
    "throws",
  ],
  [
    "an earlier item's words changed",
    "- old\n- a\n- b",
    endSplit(
      6,
      8,
      9,
      [
        { end: 5, start: 2, text: "older" },
        { end: 9, start: 9, text: "\n- " },
      ],
      14
    ),
    "throws",
  ],
] as const) {
  test(`the newline contract judges a split plan by its intent: ${name}`, () => {
    const at = plan.intent.kind === "split" ? plan.intent.cut : 0;
    if (outcome === "throws") {
      expect(() => checkedNewline(text, plan, at)).toThrow();
    } else if (outcome === "unchanged") {
      expect(checkedNewline(text, plan, at)).toEqual({ caret: at, end: at, start: at, text: "" });
    } else {
      expect(applyNewlineEdit(text, checkedNewline(text, plan, at))).toEqual(outcome);
    }
  });
}

for (const [boundary, text, plan, caret, written] of [
  [
    "the later item was not read alike before the key",
    "+ A\n  +\n  2. \n  3. C",
    {
      caret: 11,
      edits: [
        { end: 8, start: 8, text: "\n" },
        { end: 13, start: 8, text: "  " },
        { end: 14, start: 14, text: "\n" },
      ],
      intent: { blankLines: [8, 14], item: 10, kind: "remove" },
    },
    8,
    { caret: 12, text: "+ A\n\n  +\n\n  \n\n  3. C" },
  ],
  [
    "the agreed later item keeps its words and holder",
    "- A\n  1.\n\n  2. \n  3. C",
    {
      caret: 12,
      edits: [
        { end: 15, start: 10, text: "  " },
        { end: 16, start: 16, text: "\n" },
      ],
      intent: { blankLines: [16], item: 12, kind: "remove" },
    },
    15,
    { caret: 13, text: "- A\n\n  1.\n\n  \n\n  3. C" },
  ],
] as const) {
  test(`the newline contract uses the removal's run form, not an unread-predecessor refusal: ${boundary}`, () => {
    const result = applyNewlineEdit(text, checkedNewline(text, plan, caret));
    expect(result).toEqual(written);
    const typed = typeZed(result.text, result.caret);
    expect(gfmItems(typed)).toEqual([
      ["A", null, 1, null],
      ["", "A", 2, null],
      ["C", "A", 2, null],
    ]);
    expect(blockWords(firstItem(gfmTree(typed)))).toEqual(["A", "list", "Zed", "list"]);
  });
}

// Padding can change without changing either reading, so preservation of outside lines needs a
// byte check as well.
test("the newline contract reports a plan that rewrites a line outside the affected items", () => {
  const plan = endSplit(
    0,
    2,
    3,
    [
      { end: 3, start: 3, text: "\n- " },
      { end: 6, start: 6, text: " " },
    ],
    6
  );
  expect(() => checkedNewline("- a\n- b", plan, 3)).toThrow(
    "writes a line the intent does not write"
  );
});

/** A plan that splits the item whose marker starts at `item` at the start of its words, which
 *  start at `words`, with `edits` that write the marker leading them `lead` columns into its line,
 *  and leaves the caret at `caret`; `bullet` is the bullet the item's list takes, if any. */
function startSplit(
  item: number,
  words: number,
  lead: number,
  edits: readonly SourceEdit[],
  caret: number,
  bullet?: string
): NewlinePlan {
  return {
    caret,
    edits,
    intent: {
      bare: false,
      box: false,
      bullet,
      cut: words,
      item,
      kind: "split",
      lead,
      start: true,
      words,
    },
  };
}

for (const [boundary, text, written] of [
  [
    "an untouched supplied subtree",
    "- a\n  - - \n  b\n  - - ",
    { caret: 14, text: "- a\n\n  - \n  - - \n  b\n  - - " },
  ],
  [
    "an agreed paragraph after that subtree, which the run under the freed `b` keeps",
    "- a\n  - - \n  b\n  - - \n  b",
    { caret: 14, text: "- a\n\n  - \n  - - \n  b\n\n  - - \n  b" },
  ],
] as const) {
  test(`the newline contract applies check 3's pre-key premise to ${boundary}`, () => {
    const plan: NewlinePlan = {
      caret: 13,
      edits: [{ end: 8, start: 8, text: "\n  - " }],
      intent: {
        bare: false,
        box: false,
        cut: 8,
        item: 6,
        kind: "split",
        lead: 2,
        start: true,
        words: undefined,
      },
    };
    expect(applyNewlineEdit(text, checkedNewline(text, plan, 4))).toEqual(written);
  });
}

// A split at the start of the innermost item of `- - - ` empties a line of three markers, so the
// items of that item's list may take the other bullet, and only their bullet changes. Check 1
// still holds each list of the text before the key as one list of the result, and no two lists as
// one: a plan that takes the other bullet for the split item but not for Charlie parts their list,
// and one that takes it for every item joins their list to Delta's. A plan that swaps the bullets
// of a line of two markers, which reads as no thematic break, rewrites Charlie's line. The key
// writes none of these, and the full swap where no list is joined passes.
for (const [name, text, plan, written] of [
  [
    "every item of the list swapped",
    "- - - Bravo\n    - Charlie",
    startSplit(
      4,
      6,
      4,
      [
        { end: 5, start: 4, text: "*" },
        { end: 6, start: 6, text: "\n    * " },
        { end: 17, start: 16, text: "*" },
      ],
      13,
      "*"
    ),
    { caret: 13, text: "- - * \n    * Bravo\n    * Charlie" },
  ],
  [
    "Charlie left with its own bullet",
    "- - - Bravo\n    - Charlie",
    startSplit(
      4,
      6,
      4,
      [
        { end: 5, start: 4, text: "*" },
        { end: 6, start: 6, text: "\n    * " },
      ],
      13,
      "*"
    ),
    undefined,
  ],
  [
    "the list joined to Delta's",
    "- - - Bravo\n    - Charlie\n    * Delta",
    startSplit(
      4,
      6,
      4,
      [
        { end: 5, start: 4, text: "*" },
        { end: 6, start: 6, text: "\n    * " },
        { end: 17, start: 16, text: "*" },
      ],
      13,
      "*"
    ),
    undefined,
  ],
  [
    "a swap with no thematic break to avoid",
    "- - Bravo\n  - Charlie",
    startSplit(
      2,
      4,
      2,
      [
        { end: 3, start: 2, text: "*" },
        { end: 4, start: 4, text: "\n  * " },
        { end: 13, start: 12, text: "*" },
      ],
      9
    ),
    undefined,
  ],
] as const) {
  test(`the newline contract judges a bullet swap by the lists it keeps: ${name}`, () => {
    if (written === undefined) {
      expect(() => checkedNewline(text, plan, 6)).toThrow();
    } else {
      expect(applyNewlineEdit(text, checkedNewline(text, plan, 6))).toEqual(written);
    }
  });
}

// Dispatch may keep only the very lines it absorbed before the key, untouched: a split at the start
// of `A` that writes only the new marker keeps `*` in `A`'s paragraph, and at the start of `Alpha`
// keeps Alpha's heading with its underline. One that also rewrites the absorbed line or the
// underline rewrites a line that no form writes, and one that takes out the blank line after them
// so Dispatch absorbs `x` too has no form that passes: the contract throws for each, as no refusal
// covers them.
for (const [name, text, edits, written] of [
  [
    "only the new marker written",
    "- A\n  *\n    - C",
    [{ end: 2, start: 2, text: "\n- " }],
    { caret: 5, text: "- \n- A\n  *\n    - C" },
  ],
  [
    "the absorbed line rewritten",
    "- A\n  *\n    - C",
    [
      { end: 2, start: 2, text: "\n- " },
      { end: 7, start: 7, text: " " },
    ],
    undefined,
  ],
  [
    "a later line absorbed too",
    "- A\n  *\n\n  x",
    [
      { end: 2, start: 2, text: "\n- " },
      { end: 9, start: 8, text: "" },
    ],
    undefined,
  ],
  [
    "only the new marker written before a heading",
    "- Alpha\n  *\n    - \n      - Bravo",
    [{ end: 2, start: 2, text: "\n- " }],
    { caret: 5, text: "- \n- Alpha\n  *\n    - \n      - Bravo" },
  ],
  [
    "the heading's underline rewritten",
    "- Alpha\n  *\n    - \n      - Bravo",
    [
      { end: 2, start: 2, text: "\n- " },
      { end: 18, start: 18, text: " " },
    ],
    undefined,
  ],
] as const) {
  test(`the newline contract keeps only the lines Dispatch absorbed before the key: ${name}`, () => {
    const plan = startSplit(0, 2, 0, edits, 5);
    if (written === undefined) {
      expect(() => checkedNewline(text, plan, 2)).toThrow();
    } else {
      expect(applyNewlineEdit(text, checkedNewline(text, plan, 2))).toEqual(written);
    }
  });
}

test("an inline removal refuses when typed words would absorb the following ordered item", () => {
  const text = "- A\n  - 2. \n    3. C";
  const form = "- A\n\n  - \n    3. C";
  expect(gfmItems(form)).toEqual([
    ["A", null, 1, null],
    ["", "A", 2, null],
    ["C", "", 3, null],
  ]);
  expect(gfmItems(typeZed(form, 9))).toEqual([
    ["A", null, 1, null],
    ["Zed\n3. C", "A", 2, null],
  ]);
  expect(pressedNewline(text, 10)).toEqual({ caret: 10, text });
});
