import { expect, spyOn, test } from "bun:test";
import * as markdown from "mdast-util-from-markdown";

import { listNewlineEdit } from "./textarea-list-newline";
import { boxBlocks, isEmptyItemChain } from "./textarea-list-source";
import { listTabEdit } from "./textarea-list-tab";

type Key = "Enter" | "Tab";

/** A fresh last item keeps each key from reusing the box's cached readings of an earlier text,
 *  including on a rerun of this file. */
function outline(topics: number): string {
  const pairs = Array.from({ length: topics }, (_, index) => `- Topic ${index}\n  - `);
  return `${pairs.join("\n")}\n- Last ${crypto.randomUUID()}`;
}

/** An item whose words alternate with chain lines: each chain line stands under the item's words
 *  only once the chain line above it is read as a chain, so a reader that settles one chain line
 *  per whole-text read reads this text once per unit. */
function alternating(units: number): string {
  const lines = Array.from({ length: units }, () => "  - - \n  b");
  return `- a\n${lines.join("\n")}\n- Last ${crypto.randomUUID()}`;
}

function press(text: string, key: Key): void {
  if (key === "Enter") listNewlineEdit(text, text.length);
  else listTabEdit(text, text.length, false);
}

/** A line read alone, as a chain's own line is, is no whole-text read. */
function wholeReads(text: string, key: Key): number {
  const read = spyOn(markdown, "fromMarkdown");
  try {
    press(text, key);
    return read.mock.calls.filter(([value]) => String(value).length > text.length / 2).length;
  } finally {
    read.mockRestore();
  }
}

for (const key of ["Enter", "Tab"] as const) {
  test(`${key} reads as many whole texts on an 80-topic outline as on a 40-topic one`, () => {
    const reads = wholeReads(outline(40), key);
    expect(reads).toBeGreaterThan(0);
    expect(wholeReads(outline(80), key)).toBe(reads);
  });

  test(`${key} reads as many whole texts on an alternating outline of 10, 20 and 40 units`, () => {
    // Both keys run once first, so that no count holds work a key does only on its first use.
    press(alternating(2), "Enter");
    press(alternating(2), "Tab");
    const reads = [10, 20, 40].map((units) => wholeReads(alternating(units), key));
    expect(reads[0]).toBeGreaterThan(0);
    expect(reads).toEqual([reads[0], reads[0], reads[0]]);
  });
}

// `\t- 1.` goes on lazily with the words of `* a` in the quote, but its own blank line would end
// the quote and make it code, so it is no chain. While it is held, that blank line also ends the
// quote above `+ a`, so the `+` under `+ a` reads as code and would be judged no chain.
test("a lazy line of markers that its own blank line takes out of its item hides no chain below it", () => {
  const text =
    "\t- [ ]\r\n- -\r\n   - 1.\r\n>* a\r\n\t- 1.\r\n>     + a\r\n>         +\r\n        1. -";
  const starts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) starts.push(at + 1);
  const chains = starts.flatMap((at, line) => (isEmptyItemChain(text, at) ? [line + 1] : []));
  expect(chains).toEqual([3, 7]);
  expect(boxBlocks(text).at(-1)).toMatchObject({ position: { start: { line: 8 } }, type: "code" });
});
