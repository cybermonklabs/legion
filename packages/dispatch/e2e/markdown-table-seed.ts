import { createComment, createIssue, createProject } from "./api";
import { documentEditor } from "./editor";
import { POST_TABLE } from "./markdown-table-places";
import { isPhone } from "./reading-pane";
import { conversationTurn, expandedComment } from "./reference-surfaces";
import { expect, type Locator, type Page } from "./test";

export const DESKTOP = { height: 900, width: 1652 };
export const PX_TOLERANCE = 2;
export const CAP_EM = 24;
export const MIN_COL_EM = 3;

export const SHORT_TOKEN = "read".repeat(10);
export const LONG_TOKEN = "read".repeat(33);
export const LONG_PROSE =
  "Check the cache before opening the gate for traffic. ".repeat(8).trim() +
  " Then read the logs before shipping the build today.";

/** The seeded table's 12 columns: Recommendation is 14 letters (and widest in col 0),
 *  Stage is wide enough to narrow to 3em and wrap, Tag is one short word, Plan is ~80 words,
 *  Sample holds a 40-char token, Token holds a 132-char token, Mixed holds the natural-sort cycle,
 *  Reference holds references to three seeded issues, Team has 3 values, Code has 25 values,
 *  Center is centered, and Sum is right-aligned. */
export const SEEDED_HEADERS = [
  "Recommendation",
  "Stage",
  "Tag",
  "Plan",
  "Sample",
  "Token",
  "Mixed",
  "Reference",
  "Team",
  "Code",
  "Center",
  "Sum",
] as const;

export const SEEDED_ROW_COUNT = 30;

export const MIXED_CYCLE = ["item-1075", "item-998", "10", "9", "", "apple", "Banana"] as const;

export const PLACE_HEADERS = ["A", "Words", "C", "D"] as const;
export const CONTROL_PLACE_HEADERS = ["Name", "Words", "Stage", "Note"] as const;

export interface SeededRefIssue {
  readonly key: string;
  readonly status: "triage";
  readonly title: string;
}

/** GFM table markdown from headings, body rows, and optional delimiter alignment overrides. */
export function markdownTable(
  headings: readonly string[],
  rows: readonly (readonly string[])[],
  aligns: Readonly<Record<number, string>> = {}
): string {
  return [headings, headings.map((_, column) => aligns[column] ?? "---"), ...rows]
    .map((cells) => `|${cells.join("|")}|`)
    .join("\n");
}

/** Deterministic Team value for row `row` (0..29): 12 Alpha, 10 Beta, 8 Gamma. */
export function seededTeamOf(row: number): "Alpha" | "Beta" | "Gamma" {
  if (row % 10 < 4) return "Alpha";
  if (row % 10 < 7 || row === 29) return "Beta";
  return "Gamma";
}

/** Deterministic Code value for row `row` (0..29): 25 distinct values (`delta-1`..`delta-25`). */
export function seededCodeOf(row: number): string {
  return row < 25 ? `delta-${row + 1}` : `delta-${row - 24}`;
}

/** Deterministic Mixed value for row `row` (0..29). */
export function seededMixedOf(row: number): string {
  return MIXED_CYCLE[row % MIXED_CYCLE.length] ?? "";
}

/** Deterministic Reference target key for row `row` (0..29), cycling `[refC, refA, refB]` so the
 *  document order is unsorted. */
export function seededReferenceKeyOf(row: number, refs: readonly [string, string, string]): string {
  const order: readonly string[] = [refs[2], refs[0], refs[1]];
  return order[row % 3] ?? refs[0];
}

/** Rows 2, 4 and 10 hold both search words (`"cobalt"` and `"lantern"`). */
const BOTH_WORDS_ROWS: ReadonlySet<number> = new Set([2, 4, 10]);

/** Deterministic Center value for row `row` (0..29). */
export function seededCenterOf(row: number): string {
  if (row === 0) return "mid";
  if (BOTH_WORDS_ROWS.has(row)) return "**cobalt** check";
  if (row === 8) return "cobalt solo";
  return "Middle of row";
}

/** Deterministic Sum value for row `row` (0..29). */
function sumOf(row: number): string {
  if (row === 0) return "edge";
  if (BOTH_WORDS_ROWS.has(row)) return "lantern total";
  if (row === 6) return "lantern solo";
  return "Right aligned total";
}

/** Builds the 12-column, 30-body-row seeded table.
 *  Rows 2, 4, and 10 hold both `"cobalt"` (in Center, bold-marked) and `"lantern"` (in Sum);
 *  row 8 holds `"cobalt"` alone and row 6 holds `"lantern"` alone, so an AND search for
 *  `"COBALT LANTERN"` matches exactly those 3 rows. Row 28 holds a worded Dispatch link to
 *  `refs[0]` (`[Zebra link](dispatch://...)`) so sorting and searching by canonical address is
 *  distinguished from sorting by link label. */
export function seededWideTable(refs: readonly [string, string, string]): string {
  const rows = Array.from({ length: SEEDED_ROW_COUNT }, (_, row) => {
    const refKey = seededReferenceKeyOf(row, refs);
    const refCell = row === 28 ? `[Zebra link](dispatch://${refKey})` : `dispatch://${refKey}`;
    return [
      "Ready",
      "Preflight check step",
      "yes",
      LONG_PROSE,
      row === 0 ? SHORT_TOKEN : "seen",
      row === 0 ? LONG_TOKEN : "none",
      seededMixedOf(row),
      refCell,
      seededTeamOf(row),
      seededCodeOf(row),
      seededCenterOf(row),
      sumOf(row),
    ];
  });
  return markdownTable(SEEDED_HEADERS, rows, { 10: ":---:", 11: "---:" });
}

export const shortTable = markdownTable(["One", "Two", "Three"], [["a", "b", "c"]]);

/** A compact 4-column, 6-row table (fits under 240 chars for backlink excerpts). Three
 *  broad-glyph cells drive overflow alongside the 60-word cell, and its third column is
 *  right-aligned. For a backlink, 12 glyphs apiece leave room for the citation within the
 *  server's 240-character excerpt. */
export function placeTable(citation?: string): string {
  const wideCell = "W".repeat(citation === undefined ? 32 : 12);
  return markdownTable(
    PLACE_HEADERS,
    [
      [wideCell, `${"m ".repeat(59)}m`, wideCell, wideCell],
      ["a", "b", "c", "d"],
      ["a", "b", "c", "d"],
      ["a", "b", "c", "d"],
      ["a", "b", "c", citation ?? "d"],
    ],
    { 2: "---:" }
  );
}

const SIXTY_WORDS = Array.from({ length: 60 }, (_, index) => `word${index + 1}`).join(" ");

/** The framed places' 4-column, 6-body-row table: one cell of 60 words in column 2, unsorted
 *  first column for sort verification, and `"cobalt"` in 2 rows for search verification. */
export function controlPlaceTable(): string {
  return markdownTable(CONTROL_PLACE_HEADERS, [
    ["Delta", SIXTY_WORDS, "prep", "lane-one"],
    ["Alpha", "Short note", "cobalt", "lane-two"],
    ["Echo", "Second note", "prep", "lane-three"],
    ["Charlie", "Third note", "cobalt", "lane-four"],
    ["Bravo", "Fourth note", "prep", "lane-five"],
    ["Foxtrot", "Fifth note", "prep", "lane-six"],
  ]);
}

/** Seeds project CORE, three reference issues whose titles order opposite to their keys, an issue
 *  holding the 12x30 wide table + 3-column short table in its spec, and a comment by Bob holding
 *  the same 12x30 wide table. */
export async function seedTableSpecAndComment(options?: { beforeTable?: string }) {
  await createProject({ key: "CORE", name: "Core" });
  const refA = await createIssue({ project: "CORE", title: "Zebra target" });
  const refB = await createIssue({ project: "CORE", title: "Mango target" });
  const refC = await createIssue({ project: "CORE", title: "Alpha target" });
  const refs: readonly [SeededRefIssue, SeededRefIssue, SeededRefIssue] = [
    { key: refA.key, status: "triage", title: "Zebra target" },
    { key: refB.key, status: "triage", title: "Mango target" },
    { key: refC.key, status: "triage", title: "Alpha target" },
  ];
  const wideTable = seededWideTable([refA.key, refB.key, refC.key]);
  const prefix = options?.beforeTable === undefined ? "" : `${options.beforeTable}\n\n`;
  const spec = `${prefix}${wideTable}\n\n${shortTable}\n`;
  const issue = await createIssue({ project: "CORE", spec, title: "Markdown table columns" });
  const comment = await createComment(
    issue.key,
    { body: `${prefix}${wideTable}` },
    { login: "bob" }
  );
  return { comment, issue, refs, wideTable };
}

/** The enclosing Markdown table frame of `table`. */
export function frameOf(table: Locator): Locator {
  return table.locator("xpath=ancestor::*[@data-markdown-table-frame][1]");
}

/** Opens `/issues/<key>/spec` and returns the editor's tables once all `count` tables are drawn. */
export async function openSpecTables(page: Page, key: string, count = 2): Promise<Locator> {
  await page.goto(`/issues/${key}/spec`);
  // The load event can leave the app shell on screen while its editor chunks load.
  const editor = documentEditor(page);
  await editor.waitFor();
  await expect(page.getByRole("article", { name: "Document", exact: true })).toHaveAttribute(
    "data-document-drawn",
    "true"
  );
  const tables = editor.locator("table");
  await expect(tables).toHaveCount(count);
  return tables;
}

/** Expands Bob's comment (or opens the Thread dialog on phone) on the current Conversation page. */
export async function expandCommentTable(page: Page, id: string): Promise<Locator> {
  if (isPhone(page)) {
    const comment = conversationTurn(page, "comment", id);
    await comment.getByRole("button", { name: "Expand thread" }).click();
    return page.getByRole("dialog", { name: "Thread" }).locator(POST_TABLE);
  }
  const turn = await expandedComment(page, id);
  return turn.locator(POST_TABLE);
}

/** Opens `/issues/<key>/conversation` and expands Bob's comment (or Thread dialog on phone). */
export async function openCommentTable(page: Page, key: string, id: string): Promise<Locator> {
  await page.goto(`/issues/${key}/conversation`);
  return expandCommentTable(page, id);
}

/** Asserts `actual` is within `tolerance` CSS pixels of `expected`. */
export function expectPixels(
  actual: number,
  expected: number,
  message: string,
  tolerance = PX_TOLERANCE
): void {
  expect(
    Math.abs(actual - expected),
    `${message}: ${actual}px, expected ${expected}px`
  ).toBeLessThanOrEqual(tolerance);
}

/** Reads every header cell's rendered width after fonts are ready. */
export function headerWidths(table: Locator): Promise<number[]> {
  return table.evaluate(async (element) => {
    await document.fonts.ready;
    return [...element.querySelectorAll("th")].map((cell) => cell.getBoundingClientRect().width);
  });
}

/** Computes the 3em floor (3em of cell font size + horizontal padding + borders) of header `index`. */
export function columnFloor(table: Locator, index: number): Promise<number> {
  return table.evaluate(
    async (element, { col, minEm }) => {
      await document.fonts.ready;
      const cell = element.querySelectorAll("th")[col];
      if (!(cell instanceof HTMLElement)) throw new Error(`table has no header at index ${col}`);
      const style = getComputedStyle(cell);
      const px = (value: string) => Number.parseFloat(value) || 0;
      return (
        minEm * (px(style.fontSize) || 16) +
        px(style.paddingLeft) +
        px(style.paddingRight) +
        px(style.borderLeftWidth) +
        px(style.borderRightWidth)
      );
    },
    { col: index, minEm: MIN_COL_EM }
  );
}
