import { readFileSync } from "node:fs";
import {
  expectLayout,
  expectPixels,
  readTable,
  type TableLayout,
  type TableReading,
  WIDTH_TOLERANCE,
} from "./markdown-table-layout";
import { expect, type Locator, type TestInfo, test } from "./test";
import { assertPageFits } from "./unclipped";

export function markdownTable(
  headings: readonly string[],
  rows: readonly (readonly string[])[],
  aligns: Readonly<Record<number, string>> = {}
): string {
  return [headings, headings.map((_, column) => aligns[column] ?? "---"), ...rows]
    .map((cells) => `|${cells.join("|")}|`)
    .join("\n");
}

export const LONG_PROSE =
  "Check the cache before opening the gate for traffic. ".repeat(8).trim() +
  " Then read the logs now again today slowly.";

export interface WideTable {
  readonly name: string;
  readonly headings: readonly string[];
  readonly markdown: string;
  readonly layout: TableLayout;
  readonly expectShape?: (where: string, reading: TableReading) => void;
}

const COMMENT_HEADINGS = ["Workstream", "What actually changed, and its limit"];
const SHORT_HEADINGS = ["One", "Two", "Three"];
const TWELVE_HEADINGS = Array.from({ length: 12 }, (_, column) => `Column ${column + 1}`);
const FITTING_HEADINGS = ["Check", "Who holds it", "What the check found"];
export const SHORT_TABLE = markdownTable(SHORT_HEADINGS, [["a", "b", "c"]]);

export const WIDE_TABLES: readonly WideTable[] = [
  {
    expectShape(where, { columns }) {
      const [names, words] = columns;
      if (names === undefined || words === undefined) throw new Error(`${where}: two columns`);
      expect(words.content, `${where}: the paragraph column is wider than 24em`).toBeGreaterThan(
        words.em24
      );
      for (const [at, lines] of words.lines.slice(1).entries()) {
        expect(lines, `${where}: row ${at + 1}'s paragraph wraps`).toBeGreaterThan(1);
      }
      for (const [at, lines] of names.lines.entries()) {
        expect(lines, `${where}: row ${at}'s name is on one line`).toBe(1);
      }
      expectPixels(
        names.content,
        Math.max(...names.oneLines.slice(1)),
        `${where}: the name column is as wide as its widest name`,
        WIDTH_TOLERANCE
      );
    },
    headings: COMMENT_HEADINGS,
    layout: "frame",
    markdown: readFileSync(new URL("./fixtures/long-text-table.md", import.meta.url), "utf8"),
    name: "a",
  },
  {
    expectShape(where, { columns, frame, tableWidth }) {
      expect(tableWidth, `${where}: the table is narrower than its frame`).toBeLessThan(frame);
      for (const { heading, lines } of columns) {
        expect(lines, `${where}: no cell of ${heading} wraps`).toEqual(lines.map(() => 1));
      }
    },
    headings: SHORT_HEADINGS,
    layout: "one line",
    markdown: SHORT_TABLE,
    name: "b",
  },
  {
    headings: TWELVE_HEADINGS,
    layout: "scroll",
    markdown: markdownTable(TWELVE_HEADINGS, [TWELVE_HEADINGS.map(() => LONG_PROSE)]),
    name: "c",
  },
  {
    headings: FITTING_HEADINGS,
    layout: "frame",
    markdown: markdownTable(FITTING_HEADINGS, [
      ["Cache", "The release team holds it", LONG_PROSE],
      ["Gate", "The gate keepers hold it", LONG_PROSE],
    ]),
    name: "d",
  },
];

export async function keepReading(
  where: string,
  reading: TableReading,
  testInfo: TestInfo
): Promise<void> {
  const columns = reading.columns.map((column) => ({
    content: column.content,
    em24: column.em24,
    heading: column.heading,
    lines: Math.max(...column.lines),
    narrowest: Math.max(...column.narrowests),
    oneLine: Math.max(...column.oneLines),
  }));
  const summary = { ...reading, columns };
  console.log(`TABLE ${where} ${JSON.stringify(summary)}`);
  await testInfo.attach(`${where}.json`, {
    body: JSON.stringify(summary, null, 2),
    contentType: "application/json",
  });
}

export async function readWideTable(
  where: string,
  table: Locator,
  wide: WideTable,
  testInfo: TestInfo
): Promise<void> {
  await expect(table, `${where}: one table`).toHaveCount(1);
  await expect(table.locator("th"), `${where}: the table's headings`).toHaveText(wide.headings);
  const reading = await readTable(where, table);
  await keepReading(where, reading, testInfo);
  expect(expectLayout(where, reading), `${where}: the table's layout`).toBe(wide.layout);
  wide.expectShape?.(where, reading);
  await test.step(`${where}: the page does not scroll sideways`, () =>
    assertPageFits(table.page()));
}
