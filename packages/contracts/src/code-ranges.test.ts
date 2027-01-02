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

const LONG = 1 << 20;

function fill(unit: string): string {
  return unit.repeat(Math.floor(LONG / unit.length));
}

function grow(size: number, unit: (index: number) => string): string {
  const units: string[] = [];
  for (let index = 1, length = 0; length < size; index += 1) {
    units.push(unit(index));
    length += units[units.length - 1].length;
  }
  return units.join("");
}

function expectReadToItsEnd(text: string): void {
  const code = "`code`";
  const whole = `${text}\n\n${code}`;
  const start = performance.now();
  const last = codeRanges(whole).at(-1);
  expect(performance.now() - start).toBeLessThan(3000);
  expect(last).toEqual({ block: false, end: whole.length, start: whole.length - code.length });
}

const INSIDE = `\n${fill(" ")}x`;

test.each([
  ["comments", `${fill("<!-- ")}\n\n-->`],
  ["processing instructions", `${fill("<? ")}\n\n?>`],
  ["CDATA sections", `${fill("<![CDATA[ ")}\n\n]]>`],
  ["declarations", `${fill("<!a ")}\n\nb>`],
  ["declarations on quoted lines", `${fill("> <!a\n")}\nb>`],
  ["open tags", `${fill("<a b='")}\n\n'>`],
  ["HTML blocks in list items", fill("- <div>\n")],
  ["footnotes above blank lines", `${fill("[^a]: ")}${fill("\n")}`],
  ["footnotes above a line inside them all", `${fill("[^a]:")}${INSIDE}`],
  [
    "footnotes with a space in the label above a line inside them all",
    `${fill("[^a b]:")}${INSIDE}`,
  ],
  ["footnotes in quotes above a line inside them all", `${fill("> [^a]:")}${INSIDE}`],
  ["footnotes in list items above a line inside them all", `${fill("- [^a]:")}${INSIDE}`],
  ["footnotes above quoted lines", `${fill("[^a]:")}\n${fill(">\n")}`],
  ["footnote labels", fill("[^")],
  ["list markers", `${fill("- ")}${INSIDE}`],
  ["quote markers", `${fill(">")}\n${fill(">")}`],
  ["tables", `${fill("|a")}\n${fill("|-")}\n${fill("|`")}`],
  ["table rows", `|a|\n|-|\n${fill("|-|\n")}`],
  ["front matter that nothing closes", `---\n${fill("- a\n")}`],
  ["typed blocks", `${fill(":::note{#n}\n")}${INSIDE}`],
  ["classes on one block's opener", `:::note{${fill(".x ")}}\n`],
  [
    "named attributes on one block's opener",
    `:::note{${grow(LONG, (index) => `a${index}="b" `)}}\n`,
  ],
  [
    "names written alone on one block's opener",
    `:::note{${grow(LONG, (index) => `a${index} `)}}\n`,
  ],
  ["one long id on a block's opener", `:::note{#${fill("a")}}\n`],
  ["backtick runs of growing width", grow(16 * LONG, (width) => `${"`".repeat(width)} `)],
] as const)("%s are read in one pass", (_name, text) => {
  expectReadToItsEnd(text);
});

test.each([
  ["a paragraph's second line", "x\na"],
  ["a line that starts with a colon", ":"],
  ["a typed block's opener", ":::note{"],
  ["a table's rule line", "|a|\n|-"],
] as const)("a long run of spaces in %s is read in one pass", (_name, before) => {
  const text = `${before}${" ".repeat(1 << 20)}b`;
  expectReadToItsEnd(text);
});
