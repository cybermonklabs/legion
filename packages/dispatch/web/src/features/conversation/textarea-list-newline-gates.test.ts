/**
 * The newline key's one contract judges a plan against the caret before the key and the caret it
 * leaves, not only by what the result reads as: the item the intent names is the one the caret
 * stands in, a box intent stands only right after its box, the words are cut where that caret
 * splits them, the new marker stands at its lead with the padding the key writes there, the caret
 * the key leaves stands where the intent puts it, a removal writes nothing on the lines it writes
 * but its blank lines, and a split keeps the bytes of the words it cuts but for what it writes at
 * the cut. A plan that errs in any of them is the plan's own error, so the contract throws rather
 * than write it or change nothing, also where the key's own plan changes nothing: after an open
 * HTML block, or where a kept tab box would become words.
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
// item, as what stands before its marker but a footnote's label, with one space after it where its
// line holds no words and the split item's padding where it leads that item's words, a kept box's
// whose words open below included: a plan whose cut and edits agree with each other elsewhere, as
// `- on` / `- e two` for a caret after `one`, or a cut after a link that holds a hard break where
// words follow the link and the caret stands before the break, or a cut before a link from a caret
// after the hard break its words open with, where the editor's caret stands after that break,
// whose marker stands a column off where both readings still read the same list, or one column
// left of its holder's content, where the new item leaves that holder, or at the label's width,
// or whose marker takes one more space or a tab, errs, and so does a split where the key makes the
// task a box asks for, right after the box glued to its words or past the blanks a link right
// after it opens with: the contract throws.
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
  [
    "a cut after a link that holds a hard break, words after it, from a caret before the break",
    "- [a  \n  ](u) b",
    4,
    splitPlan(0, 2, 13, [{ end: 14, start: 13, text: "\n-  " }], 16),
    "the intent's cut",
  ],
  [
    "a cut after a link that holds a hard break, words after it, from a caret among the break",
    "- [a  \n  ](u) b",
    5,
    splitPlan(0, 2, 13, [{ end: 14, start: 13, text: "\n-  " }], 16),
    "the intent's cut",
  ],
  [
    "a marker line with no words that takes two spaces after its marker",
    "- a b\n  - ",
    5,
    splitPlan(0, 2, 5, [{ end: 5, start: 5, text: "\n-  " }], 9, { bare: true }),
    "is padded otherwise",
  ],
  [
    "a marker that leads a task's kept tab box with one more space",
    "10. a b\n    - [\t] c",
    8,
    {
      caret: 30,
      edits: [{ end: 14, start: 14, text: "[ ] \n    -  " }],
      intent: {
        bare: false,
        box: true,
        cut: 18,
        item: 12,
        kind: "split",
        lead: 4,
        start: true,
        words: 14,
      },
    },
    "is padded otherwise",
  ],
  [
    "a marker that leads a kept box whose words open below with one more space",
    "- [\t]\n  a",
    0,
    {
      caret: 16,
      edits: [{ end: 2, start: 2, text: "[ ] \n-  " }],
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
    "is padded otherwise",
  ],
  [
    "a marker that leads a kept box whose words open below with a tab",
    "- [\t]\n  a",
    0,
    {
      caret: 15,
      edits: [{ end: 2, start: 2, text: "[ ] \n-\t" }],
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
    "is padded otherwise",
  ],
  [
    "a split at the end of a box glued to its words, where the key makes the task",
    "- [x]Zed more",
    5,
    splitPlan(0, 2, 5, [{ end: 5, start: 5, text: "\n- " }], 8),
    "makes the task",
  ],
  [
    "a split at the end of an unchecked box glued to its words, where the key makes the task",
    "- [ ]b\n- [ ]c",
    5,
    splitPlan(0, 2, 5, [{ end: 5, start: 5, text: "\n- " }], 8),
    "makes the task",
  ],
  [
    "a split from a caret past the blanks of a link right after a box, where the key makes the task",
    "- [x][  \n  a](u)",
    7,
    splitPlan(
      0,
      2,
      5,
      [
        { end: 4, start: 4, text: "\\" },
        { end: 5, start: 5, text: "\n- " },
      ],
      10
    ),
    "makes the task",
  ],
  [
    "a cut before the link from a caret after the hard break its words open with, after a box",
    "- [x][  \n  a](u)",
    8,
    splitPlan(
      0,
      2,
      5,
      [
        { end: 4, start: 4, text: "\\" },
        { end: 5, start: 5, text: "\n- " },
      ],
      10
    ),
    "none of the caret's cuts",
  ],
  [
    "a split at the start from a caret after the hard break a link's words open with",
    "- [  \n  a](u)",
    5,
    {
      caret: 6,
      edits: [{ end: 2, start: 2, text: "\n- " }],
      intent: {
        bare: false,
        box: false,
        cut: 2,
        item: 0,
        kind: "split",
        lead: 0,
        start: true,
        words: 2,
      },
    },
    "none of the caret's cuts",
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
// handed a caret in another item, or for a box intent anywhere else in its item, it errs, though
// it reads as written, and the contract throws.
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
    "the box of a task from a caret in the next item or elsewhere in its own",
    "- [ ]b\n- [ ]c",
    { caret: 6, edits: [{ end: 5, start: 5, text: " " }], intent: { kind: "box", words: 2 } },
    [0, 1, 2, 3, 4, 6, 13],
  ],
  [
    "the box of a task with words after them from a caret elsewhere in its item",
    "- [x]Zed more",
    { caret: 6, edits: [{ end: 5, start: 5, text: " " }], intent: { kind: "box", words: 2 } },
    [0, 1, 2, 3, 4, 6, 7, 8, 9, 10, 11, 12, 13],
  ],
] as const) {
  test(`the newline contract throws on the plan of another place than the caret's: ${name}`, () => {
    for (const caret of carets) {
      expect(() => checkedNewline(text, plan, caret)).toThrow("the caret stands");
    }
  });
}

// At the end of a line inside a link whose words hold only blanks before the caret, the editor's
// caret stands before the link: right after a box the link follows, the key makes the task there,
// and the contract writes that box intent from such a caret, but not from one before the blanks.
test("the newline contract writes a box intent from a caret the key reads right after the box", () => {
  const text = "- [x][  \n  a](u)";
  const plan: NewlinePlan = {
    caret: 6,
    edits: [{ end: 5, start: 5, text: " " }],
    intent: { kind: "box", words: 2 },
  };
  expect(checkedNewline(text, plan, 7)).toEqual({ caret: 6, end: 5, start: 5, text: " " });
  expect(() => checkedNewline(text, plan, 6)).toThrow("the caret stands");
});

// After an open HTML block of kinds 1 to 5 the key changes nothing on an empty item, and only for
// a plan that the contract would write after the same block closed: a removal or a lift of an item
// that holds words, or the key's own removal with its caret elsewhere, other edits or a blank line
// left out, errs there as it does after a closed block, and the contract throws.
const OPEN_HTML_REMOVAL: NewlinePlan = {
  caret: 12,
  edits: [
    { end: 11, start: 11, text: "\n" },
    { end: 13, start: 11, text: "" },
    { end: 14, start: 14, text: "\n" },
  ],
  intent: { blankLines: [11, 14], item: 11, kind: "remove" },
};

test("the newline contract throws after an open HTML block on a removal that errs", () => {
  const text = "- y\n  <!--\n- \n- x";
  expect(checkedNewline(text, OPEN_HTML_REMOVAL, 13)).toEqual({
    caret: 13,
    end: 13,
    start: 13,
    text: "",
  });
  for (const plan of [
    { ...OPEN_HTML_REMOVAL, caret: 13 },
    { ...OPEN_HTML_REMOVAL, edits: [{ end: 0, start: 0, text: "x" }] },
    { ...OPEN_HTML_REMOVAL, edits: OPEN_HTML_REMOVAL.edits.slice(1) },
  ]) {
    expect(() => checkedNewline(text, plan, 13)).toThrow("no passing form");
  }
});

test("the newline contract throws after an open HTML block on the removal or lift of words", () => {
  const edits = [{ end: 14, start: 10, text: "" }];
  for (const intent of [
    { blankLines: [], item: 11, kind: "remove" },
    { item: 11, kind: "lift", moved: [] },
  ] as const) {
    expect(() => checkedNewline("- y\n  <!--\n- b", { caret: 10, edits, intent }, 14)).toThrow(
      "no passing form"
    );
  }
});

// So does the key's own removal or lift that writes otherwise on the line it empties or lifts,
// though its caret stands at the end of that line: the removal's edit left out, words or blanks
// on the emptied line, a box on the lifted marker line, and a removal written as a lift or a lift
// as a removal.
for (const [name, text, caret, plan] of [
  [
    "a removal whose marker stays",
    "- y\n  <!--x\n- \n- x",
    14,
    {
      caret: 15,
      edits: [
        { end: 12, start: 12, text: "\n" },
        { end: 15, start: 15, text: "\n" },
      ],
      intent: { blankLines: [12, 15], item: 12, kind: "remove" },
    },
  ],
  [
    "a removal that writes words on the line it empties",
    "- y\n  <!--x\n- \n- x",
    14,
    {
      caret: 16,
      edits: [
        { end: 12, start: 12, text: "\n" },
        { end: 14, start: 12, text: "- x" },
        { end: 15, start: 15, text: "\n" },
      ],
      intent: { blankLines: [12, 15], item: 12, kind: "remove" },
    },
  ],
  [
    "a removal that writes blanks on the line it empties",
    "- y\n  <!--x\n- \n- x",
    14,
    {
      caret: 17,
      edits: [
        { end: 12, start: 12, text: "\n" },
        { end: 14, start: 12, text: "    " },
        { end: 15, start: 15, text: "\n" },
      ],
      intent: { blankLines: [12, 15], item: 12, kind: "remove" },
    },
  ],
  [
    "a lift that writes a box on the lifted marker line",
    "- y\n  - z\n    <!--x\n  - ",
    24,
    {
      caret: 26,
      edits: [
        { end: 22, start: 20, text: "" },
        { end: 24, start: 24, text: "[ ] " },
      ],
      intent: {
        item: 22,
        kind: "lift",
        moved: [{ at: 22, marker: "-", to: { item: 0, kind: "beside" } }],
      },
    },
  ],
  [
    "a lift written as a removal",
    "- y\n  - z\n    <!--x\n  - ",
    24,
    {
      caret: 22,
      edits: [{ end: 22, start: 20, text: "" }],
      intent: { blankLines: [], item: 22, kind: "remove" },
    },
  ],
  [
    "a removal written as a lift",
    "[^1]: - y\n      <!--x\n    - ",
    28,
    {
      caret: 27,
      edits: [
        { end: 22, start: 22, text: "\n" },
        { end: 28, start: 26, text: "" },
      ],
      intent: { item: 26, kind: "lift", moved: [] },
    },
  ],
] as const) {
  test(`the newline contract throws after an open HTML block on a plan that errs on its line: ${name}`, () => {
    expect(() => checkedNewline(text, plan, caret)).toThrow("no passing form");
  });
}

// A removal writes only the blank lines it names, as the key writes them, and the line it empties,
// which keeps its holders' prefix and blanks alone. A plan that writes words or other block syntax
// on any of those lines, in one edit or in the key's three, errs, even where every form changes a
// later block too: that is no reason to change nothing, and the contract throws.
const REMOVAL: NewlinePlan["intent"] = { blankLines: [4, 7], item: 4, kind: "remove" };
for (const [name, text, at, plan] of [
  [
    "words on the emptied line",
    "- y\n- \n- x",
    6,
    {
      caret: 6,
      edits: [
        { end: 4, start: 4, text: "\n" },
        { end: 6, start: 4, text: "x" },
        { end: 7, start: 7, text: "\n" },
      ],
      intent: REMOVAL,
    },
  ],
  [
    "words between the blank lines, in one edit",
    "- y\n- \n- x",
    6,
    { caret: 4, edits: [{ end: 6, start: 4, text: "\nx\n" }], intent: REMOVAL },
  ],
  [
    "words before the item's place on the emptied line",
    "- y\n- \n- x",
    6,
    {
      caret: 7,
      edits: [
        { end: 4, start: 4, text: "\nx" },
        { end: 6, start: 4, text: "x" },
        { end: 7, start: 7, text: "\n" },
      ],
      intent: REMOVAL,
    },
  ],
  [
    "a line of words after the emptied one",
    "- y\n- \n- x",
    6,
    {
      caret: 5,
      edits: [
        { end: 4, start: 4, text: "\n" },
        { end: 6, start: 4, text: "\nx" },
        { end: 7, start: 7, text: "\n" },
      ],
      intent: REMOVAL,
    },
  ],
  ...(["x\n", "\nx", "# h\n", "\n> "] as const).map(
    (blank) =>
      [
        `${JSON.stringify(blank)} in place of the blank line after the emptied one`,
        "- y\n- \n- x",
        6,
        {
          caret: 5,
          edits: [
            { end: 4, start: 4, text: "\n" },
            { end: 6, start: 4, text: "" },
            { end: 7, start: 7, text: blank },
          ],
          intent: REMOVAL,
        },
      ] as const
  ),
  [
    "words between the blank lines of a numbered list, in one edit",
    "1. y\n2. \n3. x",
    8,
    {
      caret: 5,
      edits: [{ end: 8, start: 5, text: "\nx\n" }],
      intent: { blankLines: [5, 9], item: 5, kind: "remove" },
    },
  ],
  [
    "words in the quoted blank line after the emptied one",
    "> - y\n> - \n> - x",
    10,
    {
      caret: 10,
      edits: [
        { end: 6, start: 6, text: ">\n" },
        { end: 10, start: 8, text: "" },
        { end: 11, start: 11, text: "> x\n" },
      ],
      intent: { blankLines: [6, 11], item: 8, kind: "remove" },
    },
  ],
] as const) {
  test(`the newline contract throws on a removal that writes on a line it writes: ${name}`, () => {
    expect(() => checkedNewline(text, plan, at)).toThrow("no passing form");
  });
}

// A split keeps the bytes of the words it cuts but for what it writes at the cut and what GFM's
// reading asks it to change there. A plan that respells a mark the reading needs no respelling
// of, also beside a respelling it needs, puts a backslash before a character the split leaves
// beside no delimiter it writes, writes another empty link, or joins two lines of words outside a
// code span, writes bytes the key never writes, though both readings read it as the key's plan:
// the contract throws.
for (const [name, text, at, caret, cut, edits] of [
  ["emphasis respelled", "- *x ** b*", 7, 13, 7, [{ end: 8, start: 2, text: "_x \\*\\*_\n-  *" }]],
  [
    "emphasis in a link respelled",
    "- [*x ** a** y*](u) b",
    6,
    16,
    6,
    [{ end: 11, start: 3, text: "_x_ ](u)\n- [*\\*\\* a*\\" }],
  ],
  [
    "a strong respelled where the emphasis around it already is",
    "- ****x y*** z*",
    7,
    14,
    7,
    [
      { end: 4, start: 3, text: "_" },
      { end: 6, start: 4, text: "__" },
      { end: 8, start: 7, text: "___*\n-  ****" },
    ],
  ],
  [
    "a backslash before a literal star no delimiter touches",
    "- **x * a* y** b",
    9,
    15,
    10,
    [{ end: 11, start: 3, text: "_x \\* a_*\n-  *" }],
  ],
  [
    "a backslash before a literal run past the new item's first word",
    "- **  \n  a**",
    4,
    9,
    4,
    [{ end: 11, start: 2, text: "\\*\\*\n- \\\n  a\\*\\" }],
  ],
  [
    "a backslash before literal tildes past the new item's first word",
    "- ~~  \n  a~~",
    4,
    9,
    4,
    [{ end: 11, start: 2, text: "\\~\\~\n- \\\n  a\\~\\" }],
  ],
  [
    "backslashes inside a word the cut does not touch",
    "- a_b_c d",
    8,
    13,
    8,
    [{ end: 7, start: 3, text: "\\_b\\_c \n-" }],
  ],
  [
    "emphasis respelled in the split item",
    "- *x y* z",
    5,
    10,
    5,
    [{ end: 5, start: 2, text: "_x_ \n- *" }],
  ],
  [
    "emphasis respelled in the new item",
    "- *x y* z",
    5,
    10,
    5,
    [{ end: 7, start: 4, text: "* \n- _y_" }],
  ],
  [
    "strong inside emphasis respelled",
    "- ***Zeda***",
    6,
    15,
    6,
    [{ end: 11, start: 3, text: "__Z__*\n- *__eda__" }],
  ],
  ["a second empty link", "- a  \n  b", 6, 19, 8, [{ end: 8, start: 8, text: "[]()[]()\n- " }]],
  [
    "a line break outside a code span written as a space",
    "- Alpha x js\n  Bravo\n- Charlie",
    7,
    10,
    7,
    [
      { end: 8, start: 7, text: "\n-  " },
      { end: 15, start: 12, text: " " },
    ],
  ],
] as const) {
  test(`the newline contract throws on a split that writes bytes the key never writes: ${name}`, () => {
    expect(() => checkedNewline(text, splitPlan(0, 2, cut, edits, caret), at)).toThrow(
      "bytes are not kept"
    );
  });
}

// A task's split escapes nothing in the new item's words past its first word either.
test("the newline contract throws on a task's split that escapes a literal run it leaves alone", () => {
  const edits = [{ end: 15, start: 6, text: "\\*\\*\n- [ ] \\\n  a\\*\\" }];
  const plan = splitPlan(0, 2, 8, edits, 17, { box: true });
  expect(() => checkedNewline("- [x] **  \n  a**", plan, 8)).toThrow("bytes are not kept");
});

// Where the split cuts a strikethrough right inside a strikethrough, one strike stands on each side
// and the inner one's own delimiters go, as GFM reads no run of four tildes as two strikes; the
// contract writes that plan. Any other mark beside or inside a strike keeps its delimiters: a plan
// that drops an emphasis there throws.
for (const [text, at, caret, written] of [
  ["- ~~w ~~x y~~ z~~", 5, 10, "~~w~~\n-  ~~x y z~~"],
  ["- ~~w ~~x y~~ z~~", 9, 12, "~~w x~~\n-  ~~y z~~"],
] as const) {
  test(`the newline contract writes a split of a strike inside a strike as one strike: ${text} at ${at}`, () => {
    const plan = splitPlan(0, 2, at, [{ end: 17, start: 2, text: written }], caret);
    expect(checkedNewline(text, plan, at)).toEqual({ caret, end: 17, start: 2, text: written });
  });
}
test("the newline contract throws on a split that drops an emphasis beside a strike", () => {
  const plan = splitPlan(0, 2, 5, [{ end: 15, start: 2, text: "~~w~~\n-  ~~x y z~~" }], 10);
  expect(() => checkedNewline("- ~~w *x y* z~~", plan, 5)).toThrow("no passing form");
});

// A mark that holds nothing but a hard break before the cut cannot be written there with no words:
// the split item keeps the break alone, and the contract writes the key's plan.
test("the newline contract writes a split that leaves a mark's break alone in the split item", () => {
  const edits = [{ end: 14, start: 7, text: "\\\n  []()\n- ***" }];
  expect(checkedNewline("- ***x ***\\\n  y*** b", splitPlan(0, 2, 14, edits, 21), 14)).toEqual({
    caret: 21,
    end: 14,
    start: 7,
    text: "\\\n  []()\n- ***",
  });
});

// A mark respelled where the reading needs it stays respelled, the outer of two marks too: put
// back alone with the person's own character, GFM would read other marks. A blank before the
// delimiters of a mark that holds only a break goes with them, a strike's delimiters are its
// tildes alone, also beside a code span, a code span of the new item's words that goes on past
// its line may go on that line, each line break in it one space, and a backslash GFM reads in a
// link's address before a line break is words, not a hard break: the contract writes each plan.
for (const [name, text, at, caret, cut, edits] of [
  [
    "the outer emphasis respelled",
    "- **x * a* y** b",
    5,
    10,
    5,
    [{ end: 6, start: 2, text: "_*x*_\n-  **\\" }],
  ],
  [
    "the outer emphasis respelled, closed at the cut",
    "- **x * a* y** b",
    9,
    14,
    10,
    [{ end: 11, start: 2, text: "_*x * a*_\n-  *" }],
  ],
  [
    "a blank before an emphasis that holds only a break",
    "- **x *\\\n  a**",
    11,
    20,
    11,
    [
      { end: 11, start: 5, text: "* \\\n  []()\n- *_" },
      { end: 13, start: 12, text: "_" },
    ],
  ],
  [
    "a blank before an underscore emphasis that holds only a break",
    "- __x _\\\n  a__",
    11,
    20,
    11,
    [
      { end: 11, start: 5, text: "_ \\\n  []()\n- _*" },
      { end: 13, start: 12, text: "*" },
    ],
  ],
  [
    "a strike that holds a code span",
    "- *~~`a` y~~*",
    8,
    14,
    8,
    [{ end: 9, start: 8, text: "~~*\n-  *~~" }],
  ],
  [
    "a code span of the new item's words joined onto its line",
    "- Alpha x `js\n  Bravo`\n- Charlie",
    7,
    10,
    7,
    [
      { end: 8, start: 7, text: "\n-  " },
      { end: 22, start: 11, text: "js Bravo`" },
    ],
  ],
  [
    "a joined code span that keeps the columns past its containers",
    "- x |``` a\n  `b``c\n      ```",
    3,
    6,
    3,
    [
      { end: 4, start: 3, text: "\n-  " },
      { end: 28, start: 8, text: " a `b``c     ```" },
    ],
  ],
  [
    "a backslash that ends a link's address before a line break",
    "- **see https://x.y\\\nmore**",
    21,
    27,
    21,
    [{ end: 21, start: 20, text: "**\n- **" }],
  ],
] as const) {
  test(`the newline contract writes a split whose bytes the reading asks for: ${name}`, () => {
    const plan = splitPlan(0, 2, cut, edits, caret);
    expect(checkedNewline(text, plan, at)).toMatchObject({ caret });
  });
}

// A `>` that a lazy line opens with is words, not a quote marker: on the new marker line it takes
// the backslash that keeps it words, and the contract writes the key's plan.
test("the newline contract writes a split that escapes a lazy line's `>`", () => {
  const text = ">1. **a b**\n>  * a b\n>  * \n>  * **a b**\n    >\n>    > q";
  const plan: NewlinePlan = {
    caret: 45,
    edits: [
      { end: 39, start: 39, text: "\n>  * " },
      { end: 44, start: 40, text: "" },
      { end: 44, start: 44, text: ">    " },
      { end: 44, start: 44, text: "\\" },
    ],
    intent: {
      bare: true,
      box: false,
      cut: 39,
      item: 30,
      kind: "split",
      lead: 3,
      start: false,
      words: 32,
    },
  };
  expect(checkedNewline(text, plan, 37)).toMatchObject({ caret: 45 });
});

// Where a split moves a task's `[\t]` box to a column where GFM reads it as words, the key keeps
// the box's bytes and changes nothing, but only for a plan that leaves the caret where the intent
// puts it: the key's own plan with its caret elsewhere errs, and the contract throws.
for (const [text, at, plan, carets] of [
  [
    "99. a\n    - [\t] b",
    0,
    {
      caret: 10,
      edits: [
        { end: 4, start: 4, text: "\n100. " },
        { end: 10, start: 6, text: "     " },
      ],
      intent: {
        bare: false,
        box: false,
        cut: 4,
        item: 0,
        kind: "split",
        lead: 0,
        start: true,
        words: 4,
      },
    },
    [0, 1, 4, 5, 9, 11],
  ],
  [
    "99. a\n    - [\t] b",
    5,
    splitPlan(
      0,
      4,
      5,
      [
        { end: 5, start: 5, text: "\n100. " },
        { end: 10, start: 6, text: "     " },
      ],
      11,
      { bare: true }
    ),
    [0, 10],
  ],
  [
    "99. a b\n    - [\t] c",
    6,
    splitPlan(
      0,
      4,
      6,
      [
        { end: 6, start: 6, text: "\n100. " },
        { end: 12, start: 8, text: "     " },
      ],
      12
    ),
    [0, 11, 13],
  ],
] as const) {
  test(`the newline contract throws on a misplaced caret where a kept tab box changes nothing: ${JSON.stringify(text)} at ${at}`, () => {
    expect(checkedNewline(text, plan, at)).toEqual({ caret: at, end: at, start: at, text: "" });
    for (const moved of carets) {
      expect(() => checkedNewline(text, { ...plan, caret: moved }, at)).toThrow("does not begin");
    }
  });
}

// GFM reads `[\t]` as a task's box only where its tab takes one column, and the key keeps a moved
// `[\t]` box's bytes: it escapes the box or changes nothing. A plan that respells it as `[ ]`
// writes bytes the key never writes, and where nothing moves the tab, the contract throws.
test("the newline contract throws on a plan that respells a tab box nothing moves", () => {
  const text = "- a\n    - [\t] c";
  const edits: SourceEdit[] = [{ end: 3, start: 3, text: "\n- " }];
  expect(checkedNewline(text, splitPlan(0, 2, 3, edits, 6, { bare: true }), 3).caret).toBe(6);
  const respelled = [...edits, { end: 12, start: 11, text: " " }];
  expect(() => checkedNewline(text, splitPlan(0, 2, 3, respelled, 6, { bare: true }), 3)).toThrow(
    "reads otherwise"
  );
});
