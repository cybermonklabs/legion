/**
 * The newline key's one contract judges a plan against the caret before the key and the caret it
 * leaves, not only by what the result reads as: the item the intent names is the one the caret
 * stands in, the words are cut where that caret splits them, the new marker stands at its lead,
 * and the caret the key leaves stands where the intent puts it. A plan that errs in any of them is
 * the plan's own error, so the contract throws rather than write it or change nothing.
 */

import { expect, test } from "bun:test";

import type { SourceEdit } from "./textarea-list-edits";
import type { NewlinePlan } from "./textarea-list-newline-contract";
import { checkedNewline } from "./textarea-list-newline-intent";

/** A split of the item whose marker starts at `item`, whose words start at `words`, at `cut`, by
 *  `edits` that write its new marker `lead` characters into its line, with the caret at `caret`;
 *  `bare` and `box` as the intent names them. */
function splitPlan(
  item: number,
  words: number,
  cut: number,
  edits: readonly SourceEdit[],
  caret: number,
  { bare = false, box = false, lead = 0 } = {}
): NewlinePlan {
  return {
    caret,
    edits,
    intent: { bare, box, cut, item, kind: "split", lead, start: false, words },
  };
}

// The caret the key leaves stands where the intent puts it: past the new item's box, before the
// blank a split moves into the new item, at the end of a lifted item's marker line and of a new
// marker line that holds no words, and at the start of a task's words that open on the line after
// its kept box. Each row is the key's own plan for the press with its caret moved: before the new
// item's box, past the moved blank, before or in the new marker, on the line of the next item, at
// the start of the lifted item's words, before the kept box or in its indent. Each was written, or
// changed nothing where a word typed there changes another block; both hide the plan's error, so
// the contract throws.
for (const [text, caret, plan, carets] of [
  [
    "- [ ] a b",
    8,
    splitPlan(0, 2, 8, [{ end: 8, start: 8, text: "\n- [ ] " }], 15, { box: true }),
    [11],
  ],
  [
    "- a\n  - ",
    8,
    {
      caret: 6,
      edits: [{ end: 6, start: 4, text: "" }],
      intent: {
        item: 6,
        kind: "lift",
        moved: [{ at: 6, marker: "-", to: { item: 0, kind: "beside" } }],
      },
    },
    [2],
  ],
  ["- one two", 5, splitPlan(0, 2, 5, [{ end: 6, start: 5, text: "\n-  " }], 8), [6, 7, 9]],
  [
    "- one\n- two",
    5,
    splitPlan(0, 2, 5, [{ end: 5, start: 5, text: "\n- " }], 8, { bare: true }),
    [6, 7, 9, 10, 11, 12, 13, 14],
  ],
  [
    "[^1]: - a",
    9,
    splitPlan(6, 8, 9, [{ end: 9, start: 9, text: "\n    - " }], 16, { bare: true, lead: 4 }),
    [10, 11, 12, 13, 14, 15],
  ],
  [
    "1. x\n2. y",
    4,
    splitPlan(0, 3, 4, [{ end: 4, start: 4, text: "\n2. " }], 8, { bare: true }),
    [9, 10, 11, 12, 13],
  ],
  [
    "- a\n  b\n- c",
    7,
    splitPlan(0, 2, 7, [{ end: 7, start: 7, text: "\n- " }], 10, { bare: true }),
    [11, 12, 13, 14],
  ],
  [
    "- one\n\n  para",
    5,
    splitPlan(0, 2, 5, [{ end: 6, start: 6, text: "\n- " }], 9, { bare: true }),
    [8],
  ],
  [
    "- [x]\n  words",
    0,
    {
      caret: 15,
      edits: [{ end: 2, start: 2, text: "[ ] \n- " }],
      intent: {
        bare: false,
        box: true,
        cut: 8,
        item: 0,
        kind: "split",
        lead: -6,
        start: true,
        words: 2,
      },
    },
    [0, 1, 2, 6, 7, 8, 9, 12, 13, 14],
  ],
] as const) {
  test(`the newline contract keeps the key's own caret: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(checkedNewline(text, plan, caret).caret).toBe(plan.caret);
    for (const moved of carets) {
      expect(() => checkedNewline(text, { ...plan, caret: moved }, caret)).toThrow(
        "does not begin"
      );
    }
  });
}

// The words are cut where the caret before the key splits them, and the new marker stands as many
// characters into its line as what goes before a marker of the item's list, or, at the start of an
// item, as what stands before its marker but a footnote's label: a plan whose cut and edits agree
// with each other elsewhere, as `- on` / `- e two` for a caret after `one`, whose marker stands a
// column off where both readings still read the same list, or one column left of its holder's
// content, where the new item leaves that holder, or at the label's width, errs, and the contract
// throws.
for (const [name, text, caret, plan, reason] of [
  [
    "a cut one letter early",
    "- one two",
    5,
    splitPlan(0, 2, 4, [{ end: 4, start: 4, text: "\n- " }], 7),
    "the intent's cut",
  ],
  [
    "a definition's new line at five columns",
    "[^1]: - a",
    9,
    splitPlan(6, 8, 9, [{ end: 9, start: 9, text: "\n     - " }], 17, { bare: true, lead: 5 }),
    "the new marker's lead",
  ],
  [
    "a definition's new line in an item at seven columns",
    "- x\n  [^1]: - a",
    15,
    splitPlan(12, 14, 15, [{ end: 15, start: 15, text: "\n       - " }], 25, {
      bare: true,
      lead: 7,
    }),
    "the new marker's lead",
  ],
  [
    "a marker one column in",
    "- a",
    3,
    splitPlan(0, 2, 3, [{ end: 3, start: 3, text: "\n - " }], 7, { bare: true, lead: 1 }),
    "the new marker's lead",
  ],
  [
    "a marker one column left of its holder's content",
    "1. 1. a b\n\n   para",
    9,
    splitPlan(3, 6, 9, [{ end: 9, start: 9, text: "\n  2. " }], 15, { bare: true, lead: 3 }),
    "stands elsewhere than its lead",
  ],
  [
    "a marker one column left of an item's content after a tab box",
    "- 1. a b\n  - [\t] c",
    8,
    splitPlan(2, 5, 8, [{ end: 8, start: 8, text: "\n 2. " }], 13, { bare: true, lead: 2 }),
    "stands elsewhere than its lead",
  ],
  [
    "a split at the start of a list on a definition's first line at the label's width",
    "[^1]: 1. a",
    9,
    {
      caret: 19,
      edits: [{ end: 9, start: 9, text: "\n      2. " }],
      intent: {
        bare: false,
        box: false,
        cut: 9,
        item: 6,
        kind: "split",
        lead: 6,
        start: true,
        words: 9,
      },
    },
    "the new marker's lead",
  ],
] as const) {
  test(`the newline contract throws on a split that errs in its intent: ${name}`, () => {
    expect(() => checkedNewline(text, plan, caret)).toThrow(reason);
  });
}

// The intent names the item the caret before the key stands in, as the key reads it: the inner
// item of a line of two markers only past the outer item's marker and padding, an empty item that
// a removal or a lift takes away only from a caret on its line, and the task a box intent makes
// only from the caret right after its box. Each plan below is the key's own for another caret;
// handed a caret in another item, it errs, though it reads as written, and the contract throws.
for (const [name, text, plan, carets] of [
  [
    "a split of the inner item from a caret in the outer one",
    "- 1. a b\n  - [\t] c",
    {
      caret: 11,
      edits: [{ end: 5, start: 5, text: "\n  2. " }],
      intent: {
        bare: false,
        box: false,
        cut: 5,
        item: 2,
        kind: "split",
        lead: 2,
        start: true,
        words: 5,
      },
    },
    [0, 1, 2],
  ],
  [
    "the removal of an empty item from a caret in another",
    "- a\n- \n- b\n- ",
    {
      caret: 5,
      edits: [
        { end: 4, start: 4, text: "\n" },
        { end: 6, start: 4, text: "" },
        { end: 7, start: 7, text: "\n" },
      ],
      intent: { blankLines: [4, 7], item: 4, kind: "remove" },
    },
    [0, 1, 2, 3, 7, 8, 9, 10, 11, 12, 13],
  ],
  [
    "the lift of an empty item from a caret at the end of the words above",
    "- z\n- a b\n  - -",
    {
      caret: 18,
      edits: [
        { end: 14, start: 13, text: "\n  " },
        { end: 15, start: 15, text: " " },
      ],
      intent: {
        item: 14,
        kind: "lift",
        moved: [{ at: 14, marker: "-", to: { item: 12, kind: "beside" } }],
      },
    },
    [11],
  ],
  [
    "the box of a task from a caret in the next item",
    "- [ ]b\n- [ ]c",
    { caret: 6, edits: [{ end: 5, start: 5, text: " " }], intent: { kind: "box", words: 2 } },
    [13],
  ],
] as const) {
  test(`the newline contract throws on the plan of another item than the caret's: ${name}`, () => {
    for (const caret of carets) {
      expect(() => checkedNewline(text, plan, caret)).toThrow("not the intent's");
    }
  });
}

// GFM reads `[\t]` as a task's box only where its tab takes one column, so a plan writes a moved
// `[\t]` as `[ ]` only where the move changes what GFM reads. Where nothing moves the tab, a plan
// that respells it writes bytes the key never writes, and the contract throws.
test("the newline contract throws on a plan that respells a tab box nothing moves", () => {
  const text = "- a\n    - [\t] c";
  const edits: SourceEdit[] = [{ end: 3, start: 3, text: "\n- " }];
  expect(checkedNewline(text, splitPlan(0, 2, 3, edits, 6, { bare: true }), 3).caret).toBe(6);
  const respelled = [...edits, { end: 12, start: 11, text: " " }];
  expect(() => checkedNewline(text, splitPlan(0, 2, 3, respelled, 6, { bare: true }), 3)).toThrow(
    "reads otherwise"
  );
});
