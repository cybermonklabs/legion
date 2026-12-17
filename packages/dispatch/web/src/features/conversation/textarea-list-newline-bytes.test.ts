/**
 * The newline key's one contract holds a split to the bytes of the words it cuts
 * (`bytesKeptAcross`): it keeps them but for what it writes at the cut and what GFM's reading asks
 * it to change there. A plan that writes other bytes is the plan's own error, so the contract
 * throws rather than write it, though both readings read it as the key's plan.
 */

import { describe, expect, test } from "bun:test";

import { splitPlan } from "./textarea-list-fixture";
import { checkedNewline } from "./textarea-list-newline-intent";

// A split keeps the bytes of the words it cuts but for what it writes at the cut and what GFM's
// reading asks it to change there. A plan that respells a mark the reading needs no respelling
// of, also beside a respelling it needs, puts a backslash before a character the split leaves
// beside no delimiter it writes, or before a lazy line's `>` four columns past its containers,
// where no block opens, writes another empty link, or joins two lines of words outside a code
// span, writes bytes the key never writes, though both readings read it as the key's plan: the
// contract throws.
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
  [
    "a backslash before a lazy line's `>` four columns past its containers",
    "- a b\n      > c d",
    4,
    7,
    4,
    [
      { end: 4, start: 4, text: "\n- " },
      { end: 12, start: 12, text: "\\" },
    ],
  ],
] as const) {
  test(`the newline contract throws on a split that writes bytes the key never writes: ${name}`, () => {
    expect(() => checkedNewline(text, splitPlan(0, 2, cut, edits, caret), at)).toThrow(
      "bytes are not kept"
    );
  });
}

// The words' own quote markers stand at the content column of the items that hold the quote, four
// or more columns into their line under an item that wide or under a nested item, and are no
// words: the key's split there, which moves the words' later line a column, keeps their bytes,
// and the contract writes it.
for (const [text, at, plan, written] of [
  [
    "1.  x\n    > - a b\n    >     c d",
    15,
    splitPlan(
      12,
      14,
      15,
      [
        { end: 16, start: 15, text: "\n    > -  " },
        { end: 26, start: 24, text: "   " },
      ],
      24,
      { lead: 6 }
    ),
    "1.  x\n    > - a\n    > -  b\n    >      c d",
  ],
  [
    "> - z\n>   - > - a b\n>     >   c",
    17,
    splitPlan(
      14,
      16,
      17,
      [
        { end: 18, start: 17, text: "\n>     > -  " },
        { end: 30, start: 28, text: "   " },
      ],
      28,
      { lead: 8 }
    ),
    "> - z\n>   - > - a\n>     > -  b\n>     >    c",
  ],
] as const) {
  test(`the newline contract writes a split under a quote marker past an item's content column: ${JSON.stringify(text)}`, () => {
    const edit = checkedNewline(text, plan, at);
    expect(`${text.slice(0, edit.start)}${edit.text}${text.slice(edit.end)}`).toBe(written);
    expect(edit.caret).toBe(plan.caret);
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
  const edits = [
    { end: 39, start: 39, text: "\n>  * " },
    { end: 44, start: 40, text: "" },
    { end: 44, start: 44, text: ">    " },
    { end: 44, start: 44, text: "\\" },
  ];
  const plan = splitPlan(30, 32, 39, edits, 45, { bare: true, lead: 3 });
  expect(checkedNewline(text, plan, 37)).toMatchObject({ caret: 45 });
});

// A backslash passes only where GFM needs it, the backslashes of one run of `*`, `_` or `~` on its
// side of the cut together: undone all at once, the run would read otherwise. So a run cut in two
// takes backslashes on the side that needs them and none on the other, a run the key's opening
// delimiters stand glued to escapes only its literal part, which keeps the marks those
// delimiters open, and a plan that escapes more writes bytes the key never writes: the contract
// throws, though both readings read it as the key's plan, or, where the escape takes a mark, on
// the readings.
for (const [name, text, at, caret, edits, passes] of [
  [
    "a literal run the new item needs escaped",
    "- a**x* q*b",
    3,
    6,
    [
      { end: 3, start: 3, text: "\n- " },
      { end: 5, start: 3, text: "\\*\\*" },
    ],
    true,
  ],
  [
    "an escape the new item's words do not need",
    "- a_b_c d",
    3,
    6,
    [
      { end: 3, start: 3, text: "\n- " },
      { end: 4, start: 3, text: "\\_" },
    ],
    false,
  ],
  [
    "a run cut in two, escaped on the side that needs it",
    "- a|***",
    6,
    9,
    [
      { end: 6, start: 6, text: "\n- " },
      { end: 7, start: 6, text: "\\*" },
    ],
    true,
  ],
  [
    "a run cut in two, escaped on both sides",
    "- a|***",
    6,
    9,
    [
      { end: 6, start: 4, text: "\\*\\*" },
      { end: 6, start: 6, text: "\n- " },
      { end: 7, start: 6, text: "\\*" },
    ],
    false,
  ],
  [
    "a literal glued to the key's opening delimiters, escaped alone",
    "- **x * a* y** b",
    5,
    10,
    [
      { end: 4, start: 3, text: "_" },
      { end: 6, start: 5, text: "_*\n-  **" },
      { end: 7, start: 6, text: "\\*" },
    ],
    true,
  ],
  [
    "a literal glued to the key's opening delimiters, escaped with them",
    "- **x * a* y** b",
    5,
    10,
    [
      { end: 4, start: 3, text: "_" },
      { end: 6, start: 5, text: "_*\n-  \\*\\*" },
      { end: 7, start: 6, text: "\\*" },
    ],
    false,
  ],
] as const) {
  test(`the newline contract judges a run's backslashes together: ${name}`, () => {
    const plan = splitPlan(0, 2, at, edits, caret);
    if (passes) expect(checkedNewline(text, plan, at)).toMatchObject({ caret });
    else expect(() => checkedNewline(text, plan, at)).toThrow();
  });
}

// A literal backtick string the cut divides leaves on the left a part that would close an earlier
// string of its length as a code span: the earlier string takes the backslash, since one inside a
// code span escapes nothing. A plan that leaves it out changes the words, and one that escapes an
// earlier string of another length writes a backslash GFM does not need: the contract throws.
for (const [name, text, at, caret, edits, failure] of [
  [
    "takes a backslash before an earlier string the left part would close",
    "- x `a ```b",
    8,
    12,
    [
      { end: 4, start: 4, text: "\\" },
      { end: 8, start: 8, text: "\n- " },
    ],
    undefined,
  ],
  [
    "throws where the left part closes it into a code span",
    "- x `a ```b",
    8,
    11,
    [{ end: 8, start: 8, text: "\n- " }],
    "the split paragraph's words are not kept",
  ],
  [
    "throws on a backslash before an earlier string of another length",
    "- x ``a ```b",
    9,
    14,
    [
      { end: 4, start: 4, text: "\\" },
      { end: 5, start: 5, text: "\\" },
      { end: 9, start: 9, text: "\n- " },
    ],
    "the split paragraph's bytes are not kept",
  ],
] as const) {
  test(`the newline contract on a divided backtick string ${name}`, () => {
    const plan = splitPlan(0, 2, at, edits, caret);
    if (failure === undefined) expect(checkedNewline(text, plan, at)).toMatchObject({ caret });
    else expect(() => checkedNewline(text, plan, at)).toThrow(failure);
  });
}

// An emphasis or a strong right inside a mark of its kind may go on a side of a split only where
// no spelling of the marks beside the cut there, each with the person's character or the other in
// all its delimiters on that side, keeps every mark: there each word keeps every other mark it
// stood under. A plan that leaves one out where the person's own spelling keeps it, or where
// another spelling does, writes bytes the key never writes, and the contract throws.
for (const [name, text, at, caret, kept, droppedCaret, dropped] of [
  [
    "where the person's spelling keeps it",
    "- *a _b x y_*",
    9,
    14,
    [{ end: 10, start: 9, text: "_*\n-  *_" }],
    14,
    [
      { end: 10, start: 9, text: "_*\n-  *" },
      { end: 12, start: 11, text: "" },
    ],
  ],
  [
    "where a strong's own spelling keeps it",
    "- **a __b x y__**",
    11,
    18,
    [{ end: 12, start: 11, text: "__**\n-  **__" }],
    18,
    [
      { end: 12, start: 11, text: "__**\n-  **" },
      { end: 15, start: 13, text: "" },
    ],
  ],
  [
    "where the other character on the inner mark keeps it",
    "- **x * a* y** b",
    5,
    10,
    [
      { end: 4, start: 3, text: "_" },
      { end: 6, start: 5, text: "_*\n-  **" },
      { end: 7, start: 6, text: "\\*" },
    ],
    9,
    [
      { end: 4, start: 3, text: "" },
      { end: 6, start: 5, text: "*\n-  **" },
      { end: 7, start: 6, text: "\\*" },
    ],
  ],
  [
    "where respelling the person's own closers keeps it",
    "- a *w0 __w1 *w2 __w3 *w4 __w5 *w6 k*__*__*__* b",
    33,
    56,
    [
      { end: 33, start: 33, text: "*__*__*__*\n- *___*****_" },
      { end: 37, start: 36, text: "_" },
      { end: 39, start: 37, text: "**" },
      { end: 42, start: 40, text: "**" },
      { end: 43, start: 42, text: "_" },
    ],
    52,
    [
      { end: 33, start: 33, text: "*__*__*__*\n- *_____" },
      { end: 40, start: 36, text: "" },
      { end: 43, start: 42, text: "_" },
    ],
  ],
] as const) {
  test(`the newline contract throws on a split that leaves out a mark of its kind ${name}`, () => {
    expect(checkedNewline(text, splitPlan(0, 2, at, kept, caret), at)).toMatchObject({ caret });
    const plan = splitPlan(0, 2, at, dropped, droppedCaret);
    expect(() => checkedNewline(text, plan, at)).toThrow(
      "the split paragraph's bytes are not kept"
    );
  });
}

// Four emphases glued at both ends of the new item's words have no spelling there: that side
// leaves out the fewest marks inside an emphasis, one, and the contract takes it. It throws on a
// side that leaves out one more, and on one that leaves out the emphasis the first words stood
// under alone, which they lose.
describe("the newline contract on a side with no spelling of its marks", () => {
  const text = "- *a _b *c _d x y_*_*";
  test("takes the side that leaves out the fewest emphases", () => {
    const edits = [
      { end: 16, start: 15, text: "_*_*\n-  _*_" },
      { end: 21, start: 20, text: "" },
    ];
    expect(checkedNewline(text, splitPlan(0, 2, 15, edits, 22), 15)).toMatchObject({ caret: 22 });
  });
  test("throws on a side that leaves out one more", () => {
    const edits = [
      { end: 16, start: 15, text: "_*_*\n-  *_" },
      { end: 18, start: 17, text: "" },
      { end: 19, start: 18, text: "" },
    ];
    const plan = splitPlan(0, 2, 15, edits, 22);
    expect(() => checkedNewline(text, plan, 15)).toThrow(
      "the split paragraph's bytes are not kept"
    );
  });
  test("throws on a side that leaves out the only emphasis over words", () => {
    const edits = [
      { end: 3, start: 2, text: "" },
      { end: 16, start: 15, text: "_*_\n-  _*_" },
      { end: 21, start: 20, text: "" },
    ];
    const plan = splitPlan(0, 2, 15, edits, 20);
    expect(() => checkedNewline(text, plan, 15)).toThrow(
      "the split paragraph's words are not kept"
    );
  });
});

// Emphases and strongs nested in turn, every closer glued, with `.` opening the new item's words,
// have no spelling there even with a mark's own closers respelled: that side leaves out an
// emphasis a strong holds, which the emphasis further out still gives its words.
test("the newline contract takes a side that leaves out an emphasis an outer one covers", () => {
  const text = "- *a **b *c **z *x .y*******";
  const edits = [
    { end: 19, start: 18, text: "*******\n-  *****_" },
    { end: 22, start: 21, text: "_" },
    { end: 25, start: 24, text: "" },
  ];
  expect(checkedNewline(text, splitPlan(0, 2, 18, edits, 28), 18)).toMatchObject({ caret: 28 });
});
