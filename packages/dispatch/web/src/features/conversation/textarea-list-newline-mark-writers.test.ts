/**
 * The newline key's split inside marks writes the delimiters the run table decides
 * (`markSplit`), from every writer that closes marks: inside the words, after a run of hard breaks
 * the split item keeps, at the end of a line, in a link over a line break and at a line that a
 * Unicode blank ends; the line after a line-end split stands at the new item's content column
 * though marks open again on it; a footnote call is a scope of its own; a side with no spelling
 * of its marks leaves out the fewest marks right inside one of their kind, and marks nested in
 * turn keep their kinds; an earlier backtick string the left part of a divided one would close
 * takes a backslash; and the escape pass escapes no line-start marker that no reading reads as a
 * block.
 */

import { expect, test } from "bun:test";

import { itemRuns, pressNewline } from "./textarea-list-fixture";

// Each writer takes the delimiters the run table decides, with the definitions of the whole text
// in its reading: two emphases glued at both ends take `_` on the inner one where they would read
// as strong, a literal run at the cut takes backslashes where it would pair otherwise, and a mark
// that opens right where the new item's words start takes the other character there.
for (const [name, before, at, after, caret] of [
  [
    "inside the words, a reference link after the marks",
    "- **x * a* y** b [r][1]\n\n[1]: /u",
    5,
    "- *_x_*\n-  **\\* a* y** b [r][1]\n\n[1]: /u",
    10,
  ],
  [
    "after a run of hard breaks the split item keeps",
    "- *_x  \n  *a* y_* [r][1]\n\n[1]: /u",
    9,
    "- *_x_*  \n  []()\n- *__a_ y_* [r][1]\n\n[1]: /u",
    22,
  ],
  ["at the end of a line", "- **x * a*\n  y** b", 10, "- *_x * a_*\n- \n  *y** b", 14],
  [
    "in a link over a line break",
    "- **x * [a\n  ](u)* y** b",
    10,
    "- *_x * [a](u)_*\n- **[ ](u)* y** b",
    22,
  ],
  [
    "at a line a no-break space ends",
    "- **x * a*\u00a0\n  y** b",
    10,
    "- *_x * a_*\n- \u00a0\n  *y** b",
    14,
  ],
] as const) {
  test(`the newline key writes the delimiters the run table decides ${name}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
  });
}

// After a line-end split inside marks that go on past the line, the next line moves to the new
// item's content column, where it would be code four or more columns past it, and the marks open
// again at its words, after the indent it is written with: opened so, the line opens no block.
for (const [before, at, after, caret] of [
  ["- a **b\n      > c** d", 7, "- a **b**\n- \n  **> c** d", 12],
  ["10. a *b\n    \tc* d", 8, "10. a *b*\n11. \n    *c* d", 14],
  ...[23, 26, 28].map(
    (at) =>
      [
        "- a\n  10. **see https://x.y\\\n      more**",
        at,
        "- a\n  10. **see https://x.y\\**\n- \n  **more**",
        33,
      ] as const
  ),
] as const) {
  test(`the newline key puts the line after a split inside marks at the new item's column: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
  });
}

// A footnote call is a construct the editor holds as one unit: a caret inside it stands at its
// nearer edge, its start where both are as near, and the split keeps the call whole on one side; a
// caret right before its `[` or right after its `]` stays where it is. In marks the call is no
// scope that delimiters pair across, so the marks around it split as around any word, and the
// delimiters the run table decides go beside it, also where they take the other character.
for (const [before, carets, after, caret] of [
  ["- **x [^1] y**\n\n[^1]: n", [5], "- **x**\n-  **[^1] y**\n\n[^1]: n", 10],
  ["- **x [^1] y**\n\n[^1]: n", [6, 7, 8], "- **x** \n- **[^1] y**\n\n[^1]: n", 13],
  ["- **x [^1] y**\n\n[^1]: n", [9, 10], "- **x [^1]**\n-  **y**\n\n[^1]: n", 15],
  ["- **x [^1] y**\n\n[^1]: n", [11], "- **x [^1]** \n- **y**\n\n[^1]: n", 18],
  ["- [a [^1] b](u)\n\n[^1]: n", [4], "- [a](u)\n- [ [^1] b](u)\n\n[^1]: n", 12],
  ["- [a [^1] b](u)\n\n[^1]: n", [5, 6, 7], "- [a ](u)\n- [[^1] b](u)\n\n[^1]: n", 13],
  ["- [a [^1] b](u)\n\n[^1]: n", [8, 9], "- [a [^1]](u)\n- [ b](u)\n\n[^1]: n", 17],
  ["- [a [^1] b](u)\n\n[^1]: n", [10], "- [a [^1] ](u)\n- [b](u)\n\n[^1]: n", 18],
  ["- **x * a* [^1] y** b\n\n[^1]: n", [5], "- *_x_*\n-  **\\* a* [^1] y** b\n\n[^1]: n", 10],
  ["- **x * a* [^1] y** b\n\n[^1]: n", [11, 13], "- *_x * a_* \n- *[^1] y** b\n\n[^1]: n", 16],
] as const) {
  test(`the newline key keeps a footnote call whole on one side: ${JSON.stringify(before)} at ${carets.join(", ")}`, () => {
    for (const at of carets) expect(pressNewline(before, at)).toEqual({ caret, text: after });
  });
}

// Four emphases glued at both ends of one side have no spelling of `*` and `_` that GFM reads with
// all four: that side leaves out the fewest that stand right inside an emphasis, as the editor
// holds such a mark once, and every word keeps its emphasis.
test("the newline key leaves out an emphasis right inside one where no spelling keeps them all", () => {
  expect(pressNewline("- *a _b *c _d x y_*_*", 15)).toEqual({
    caret: 22,
    text: "- *a _b *c _d x_*_*\n-  _*_y_*_",
  });
});

// Emphases nested in turn ten to twelve deep, their closers glued: the new item's side keeps three
// of them, which no fewer drops allow, and the press takes milliseconds, as the byte rule counts
// the fewest drops once per side.
for (const [text, caret, after, caretAfter] of [
  [
    "- a _w0 *w1 _w2 *w3 _w4 *w5 _w6 *w7 _w8 *w9 k*_*_*_*_*_ b",
    44,
    "- a _w0 *w1 _w2 *w3 _w4 *w5 _w6 *w7 _w8 *w9*_*_*_*_*_ \n- _*_k_*_ b",
    60,
  ],
  [
    "- a _w0 *w1 _w2 *w3 _w4 *w5 _w6 *w7 _w8 *w9 _w10 k_*_*_*_*_*_ b",
    49,
    "- a _w0 *w1 _w2 *w3 _w4 *w5 _w6 *w7 _w8 *w9 _w10_*_*_*_*_*_ \n- _*_k_*_ b",
    66,
  ],
  [
    "- a _w0 *w1 _w2 *w3 _w4 *w5 _w6 *w7 _w8 *w9 _w10 *w11 k*_*_*_*_*_*_ b",
    54,
    "- a _w0 *w1 _w2 *w3 _w4 *w5 _w6 *w7 _w8 *w9 _w10 *w11*_*_*_*_*_*_ \n- _*_k_*_ b",
    72,
  ],
] as const) {
  test(`the newline key splits emphases nested in turn glued deep: ${JSON.stringify(text)}`, () => {
    expect(pressNewline(text, caret)).toEqual({ caret: caretAfter, text: after });
  });
}

// Seven emphases and strongs nested in turn, their closers glued after the words, at every caret
// among the inner words and in every kind of list `itemRuns` reads, which reads no footnote
// definition: the new item's side respells the marks where they would pair otherwise, and each
// character keeps each kind of mark it stood under.
const NESTED_IN_TURN = "a *w0 __w1 *w2 __w3 *w4 __w5 *w6 k*__*__*__* b";
for (const [head, tail] of [
  ["- ", ""],
  ["9. ", ""],
  ["- [ ] ", ""],
  ["> - ", ""],
  ["- p\n  - ", ""],
  ["- [x] ", "\n- z"],
  ["1. ", "\n   - k"],
] as const) {
  test(`the newline key keeps the kinds of marks nested in turn: ${JSON.stringify(head)}`, () => {
    const text = `${head}${NESTED_IN_TURN}${tail}`;
    const kinds = (runs: ReturnType<typeof itemRuns>[number][1]) =>
      runs.flatMap(([words, marks]) =>
        [...words.replace(/\s/g, "")].map(
          (char) => `${char} ${[...new Set(marks.split("+"))].join("+")}`
        )
      );
    const before = itemRuns(text);
    const item = before.findIndex(([, runs]) => runs.some(([words]) => words.includes("w0")));
    for (let at = head.length + 28; at <= head.length + 33; at++) {
      const pressed = pressNewline(text, at);
      if (pressed === undefined) throw new Error(`the box takes no newline key at ${at}`);
      const after = itemRuns(pressed.text);
      expect([...kinds(after[item][1]), ...kinds(after[item + 1][1])]).toEqual(
        kinds(before[item][1])
      );
    }
  });
}

// The left part of a literal backtick string the caret divides would close an earlier string of
// its length into a code span: the earlier string takes the backslash, as one inside a code span
// escapes nothing, and every character stays words.
test("the newline key escapes an earlier backtick string the left part would close", () => {
  expect(pressNewline("- x `a ```b", 8)).toEqual({ caret: 12, text: "- x \\`a `\n- ``b" });
  expect(pressNewline("- x ``a ```b", 9)).toEqual({ caret: 12, text: "- x ``a `\n- ``b" });
});

// A line of list markers alone that a split leaves on a later line of the paragraph is words in
// every reading where the box reads no chain of empty items there: it stays as written.
test("the newline key escapes no marker line the box reads as words", () => {
  expect(pressNewline("- a\n  10. a b\n      1) c", 22)).toEqual({
    caret: 25,
    text: "- a\n  10. a b\n      1)\n-  c",
  });
});

// A run of 32,000 backslashes is one walk of the byte rule, not one walk back from each byte: the
// press writes its split.
test("the newline key splits after a long run of backslashes", () => {
  const backslashes = "\\".repeat(32000);
  expect(pressNewline(`- a ${backslashes} b`, 32004)).toEqual({
    caret: 32007,
    text: `- a ${backslashes}\n-  b`,
  });
});
