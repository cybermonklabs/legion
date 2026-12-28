import { expect, test } from "bun:test";
import { DISPATCH_CODE_RANGES } from "@legion/contracts";

import { codeRanges } from "./code-ranges";

function codeOf(text: string): string[] {
  return codeRanges(text, { wholeText: true }).map((range) => text.slice(range.start, range.end));
}

test.each(DISPATCH_CODE_RANGES.map((row) => [row.name, row.body, row.code] as const))(
  "%s",
  (_name, text, code) => {
    expect(codeOf(text)).toEqual([...code]);
  }
);

test("a leading byte order mark is dropped from a whole text and kept in a piece", () => {
  const text = "\ufeff    dispatch://CORE-1";
  expect(codeRanges(text)).toEqual([]);
  expect(codeRanges(text, { wholeText: true })).toEqual([
    { block: true, end: text.length, start: 1 },
  ]);
});

test.each([
  ["comments", "<!-- ", "\n\n-->"],
  ["processing instructions", "<? ", "\n\n?>"],
  ["CDATA sections", "<![CDATA[ ", "\n\n]]>"],
  ["declarations", "<!a ", "\n\nb>"],
  ["declarations on quoted lines", "> <!a\n", "\nb>"],
  ["open tags", "<a b='", "\n\n'>"],
  ["footnotes above blank lines", "[^a]: ", "\n".repeat(1 << 20)],
] as const)("unclosed %s are read in one pass", (_name, unit, tail) => {
  const text = unit.repeat(Math.floor((1 << 20) / unit.length)) + tail;
  const start = performance.now();
  codeRanges(text);
  expect(performance.now() - start).toBeLessThan(3000);
});

test.each([
  ["a paragraph's second line", "x\na"],
  ["a line that starts with a colon", ":"],
  ["a typed block's opener", ":::note{"],
  ["a table's rule line", "|a|\n|-"],
] as const)("a long run of spaces in %s is read in one pass", (_name, before) => {
  const text = `${before}${" ".repeat(1 << 20)}b`;
  const start = performance.now();
  codeRanges(text);
  expect(performance.now() - start).toBeLessThan(3000);
});
