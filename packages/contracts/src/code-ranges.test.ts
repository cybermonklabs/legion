import { expect, test } from "bun:test";

import { codeRanges } from "./code-ranges";
import { DISPATCH_CODE_RANGES } from "./dispatch-code-ranges";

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
] as const)("unclosed %s are read in one pass", (_name, unit, tail) => {
  const text = unit.repeat(Math.floor((1 << 20) / unit.length)) + tail;
  const start = performance.now();
  codeRanges(text);
  expect(performance.now() - start).toBeLessThan(3000);
});
