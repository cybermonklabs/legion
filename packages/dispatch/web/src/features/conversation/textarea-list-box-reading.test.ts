import { expect, spyOn, test } from "bun:test";
import * as markdown from "mdast-util-from-markdown";

import { boxBlocks, isEmptyItemChain } from "./textarea-list-box-reading";
import { listNewlineEdit } from "./textarea-list-newline";
import { probedBlocks } from "./textarea-list-reading";

/** `head`, then `unit` `units` times, then an item whose fresh words keep the box from reusing a
 *  reading of an earlier text, also on a rerun of this file. */
function repeated(head: string, unit: string, units: number): string {
  return `${head}\n${Array.from({ length: units }, () => unit).join("\n")}\n- Last ${crypto.randomUUID()}`;
}

/** How many times `run` reads a text longer than half of `text`: a line read alone is no
 *  whole-text read. */
function wholeReads(text: string, run: () => unknown): number {
  const read = spyOn(markdown, "fromMarkdown");
  try {
    run();
    return read.mock.calls.filter(([value]) => String(value).length > text.length / 2).length;
  } finally {
    read.mockRestore();
  }
}

function boxReads(text: string): number {
  return wholeReads(text, () => boxBlocks(text));
}

function enterReads(text: string, caret = text.length): number {
  return wholeReads(text, () => {
    try {
      listNewlineEdit(text, caret);
    } catch {
      // A press the key refuses still made its reads.
    }
  });
}

/** The line numbers the box reads as chains of empty items. */
function chainLines(text: string): number[] {
  const starts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) starts.push(at + 1);
  return starts.flatMap((at, line) => (isEmptyItemChain(text, at) ? [line + 1] : []));
}

// Each unit's line of markers four columns in is a chain only once the unit above it holds one,
// and the line of markers one column in between them is no chain anywhere: a trial that probed
// those lines too stopped its batch at the first of them, so the box read the text once more per
// unit. Leaving their probes out settles every unit in the same reads.
test("the box reads a cascade of chains under lines of markers no item holds in as many whole texts at 8 units and at 400", () => {
  const counts = [8, 400].map((units) => boxReads(repeated("* a", "  b\n - - \n    * -", units)));
  expect(counts).toEqual([6, 6]);
});

// Each unit's `1. -` is a chain once the one above it is, and the deep `*` after it is then code:
// a trial left that `1. -` out as apart only beside the deep `*` it also probed, so it goes back
// in once the read without the deep `*` puts it right after words.
test("the box reads a cascade of numbered chains beside deep markers in as many whole texts at 8 units and at 200", () => {
  const unit = "        *\n      2.\n      *\n    1. -\n    code";
  const counts = [8, 200].map((units) => boxReads(repeated("- a", unit, units)));
  expect(counts).toEqual([4, 4]);
});

test("the box reads chains under deeper lines in five whole texts at 10 units and at 200", () => {
  const unit = "  - - \n    - -\n  a\n  a\n      -";
  const counts = [10, 200].map((units) => boxReads(repeated("- - a", unit, units)));
  expect(counts).toEqual([5, 5]);
});

// A cascade whose chains alternate with lines that a held chain turns to words settles one unit
// a round: each unit's chain holds only once the unit above it does, and the line between them
// that the pass first holds turns to words once probed, which changes the next unit's context, so
// only a read with the probes above each line can judge it. The reads grow with the units, each
// round's alike, within the loop's bound of 1 + 10(c + 1) for `c` candidates.
for (const [name, head, unit, reads] of [
  ["quoted markers", "* a", "  *\n   > - -\n\ta\n\t1)", (units: number) => 3 * units - 3],
  [
    "numbered markers beside code",
    "- - a",
    "  1)\n    - - \n- 1.\n    1.\n      code\na",
    (units: number) => 4 * units - 5,
  ],
] as const) {
  test(`the box reads a cascade of ${name} as many times again for each unit at 4 and 16 units`, () => {
    const counts = [4, 16].map((units) => boxReads(repeated(head, unit, units)));
    expect(counts).toEqual([reads(4), reads(16)]);
  });
}

// Where a chain line's probe would leave it apart only beside a deep line's probe, the box reads
// it as a chain with its own probe, as the reader that reads each line with the probes of the
// chains above it does: the blocks are the text read with every chain's probe.
for (const [text, chains] of [
  [
    "- a\n        1)\n\t- -\n     code\n        1)\n\t- -\n     code\n        1)\n\t- -\n     code\n- Last",
    [3, 6, 9],
  ],
  [
    "- a\n        *\n      2.\n      *\n    1. -\n    code\n        *\n      2.\n      *\n    1. -\n    code\n        *\n      2.\n      *\n    1. -\n    code\n- Last",
    [5, 10, 15],
  ],
] as const) {
  test(`the box's blocks hold each chain it reads: ${JSON.stringify(text)}`, () => {
    expect(chainLines(text)).toEqual([...chains]);
    const starts = [0];
    for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) {
      starts.push(at + 1);
    }
    const probes = chains.map((line) => ({ at: starts[line - 1], text: "\n" }));
    expect(boxBlocks(text)).toEqual(probedBlocks(text, probes).blocks);
  });
}

test("Enter after numbered empty items reads the text, the form and the typed form in few whole texts", () => {
  expect(enterReads(`- A\n  1.\n\n  2. \n  3. C\n\nLast ${crypto.randomUUID()}`, 22)).toBe(7);
});

// The census's presses that read the most whole texts: the key tries four forms, and each form and
// the typed word after it read their chains again.
for (const [inner, caret] of [
  ["    1. 1.", 40],
  ["    - -", 37],
  ["    > - -", 41],
  ["    > 1. 1.", 44],
] as const) {
  test(`Enter inside an outline of chains with ${JSON.stringify(inner)} under each reads its texts in a fixed number of whole texts`, () => {
    const lines = Array.from({ length: 8 }, () => `  - - \n${inner}\n  b`);
    const text = `- a\n${lines.join("\n")}\n- Last ${crypto.randomUUID()}`;
    expect(enterReads(text, caret)).toBe(36);
  });
}

// Each table row the split moves takes a backslash before its delimiter row, and the check reads
// whether each is needed: one read of a snippet of every row's lines confirms them all, so the key
// reads as many whole texts over 3 rows as over 300.
test("Enter over 3 and 300 pairs of table rows that the split moves reads six whole texts", () => {
  const counts = [3, 300].map((rows) => {
    const pairs = Array.from({ length: rows }, () => "x | y\n-|-");
    const head = "- a | b | c";
    const text = `${head}\n${pairs.join("\n")}\n\nLast ${crypto.randomUUID()}`;
    return enterReads(text, head.length);
  });
  expect(counts).toEqual([6, 6]);
});

// A join writes a backslash at a hard break and plans the newline in the text it writes, or in that
// text with a run escaped (a scaffold): one more text, whatever the words before it hold.
for (const [name, words, caret] of [
  ["a hard break after a run of `*`", (lead: string) => `- ${lead} a*  \n  b *c*`, 3],
  ["a hard break inside a link's words", (lead: string) => `- ${lead} [a  \n  ](u) b`, 3],
  ["a hard break inside strong words", (lead: string) => `- ${lead} __a  \n  b__ *c*`, 4],
] as const) {
  test(`Enter before ${name} reads four whole texts after 10 words and after 1,000`, () => {
    const counts = [10, 1000].map((count) => {
      const lead = Array.from({ length: count }, (_, index) => `w${index}`).join(" ");
      return enterReads(words(lead), 2 + lead.length + caret);
    });
    expect(counts).toEqual([4, 4]);
  });
}
