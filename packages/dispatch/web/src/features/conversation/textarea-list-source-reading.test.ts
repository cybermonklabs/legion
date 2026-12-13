import { expect, spyOn, test } from "bun:test";
import * as markdown from "mdast-util-from-markdown";

import { listNewlineEdit } from "./textarea-list-newline";
import { listTabEdit } from "./textarea-list-tab";

/** A fresh last item keeps each key from reusing the box's cached readings of an earlier text,
 *  including on a rerun of this file. */
function outline(topics: number): string {
  const pairs = Array.from({ length: topics }, (_, index) => `- Topic ${index}\n  - `);
  return `${pairs.join("\n")}\n- Last ${crypto.randomUUID()}`;
}

/** A line read alone, as a chain's own line is, is no whole-text read. */
function wholeReads(text: string, key: "Enter" | "Tab"): number {
  const read = spyOn(markdown, "fromMarkdown");
  try {
    if (key === "Enter") listNewlineEdit(text, text.length);
    else listTabEdit(text, text.length, false);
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
}
