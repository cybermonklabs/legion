/** The time a stored spec of twenty Markdown tables takes to draw in the live editor, each table in
 *  its frame with the line above it: the editor opens the server's document over its Yjs room. Its
 *  claim is a wall-clock time, so it runs one row at a time in chromium-alone and in no other.
 *
 *  @stack real the spec is stored by the server and the timed draw is the live editor opening it
 *  over the document's Yjs room */
// The file imports only modules the base has too, so the tester can check it out onto the base
// with its entry in `clockSpecNames` and nothing else.
import { createIssue, createProject } from "./api";
import { documentEditor } from "./editor";
import { expect, test } from "./test";

// DOM snapshots and screencast add renderer work inside the measured draw.
// Failed first attempts retain actions and console, but not network data:
// Playwright 1.64.1 records the network only when DOM snapshots are enabled.
test.use({ trace: { mode: "retain-on-first-failure", screenshots: false, snapshots: false } });

declare global {
  interface Window {
    /** `performance.now()` read in the frame after the 20th table was in the page, laid out,
     *  with its frame's line drawn; `undefined` until then. */
    __twentyTablesDrawnAt?: number;
  }
}

/**
 * A spec of 20 tables, each of 10 columns and 20 rows, with cells of 1 to 30 words, opened 7
 * times, each in a new page. An observer armed before the navigation reads `performance.now()` -
 * the time since the navigation started - in a `requestAnimationFrame` after a `MutationObserver`
 * sees the 20th table in the page and laid out, and, where a frame holds it, with the frame's line
 * drawn, so at the head a bare table painted before its frame's line does not end the reading. The
 * row prints the 7 times and their fastest. It asserts nothing of the time itself: `k-speed` in
 * the issue's Verification document compares 7 alternated head/base pairs of this row, each
 * pair's ratio the head's fastest of 7 loads over the base's fastest. The median of the 7 ratios
 * must be at most 1.10; the 10 ms busy-loop control's median must exceed 1.10. The tester runs the
 * base with this file and its entry in `clockSpecNames` checked out onto it. This spec runs in
 * `chromium-alone`, out of the default selection: `bun run e2e --
 * --project=chromium-alone --workers=1 e2e/markdown-table-speed.e2e.ts`.
 */

/** The page of the other table rows: a 900 px document column beside the sidebar and margin. */
const DESKTOP = { height: 900, width: 1652 };
const TABLES = 20;
const COLUMNS = 10;
const ROWS = 20;
const LOADS = 7;
const MAX_WORDS = 30;

const WORDS = [
  "check",
  "cache",
  "gate",
  "traffic",
  "ledger",
  "mirror",
  "replay",
  "build",
  "night",
  "region",
  "deploy",
  "branch",
  "record",
  "signal",
  "window",
  "harbor",
] as const;

/** Cell `column` of row `row` of table `table`: 1 to 30 words, the count and the words fixed by
 *  the cell's place, so every load and every build reads the same spec. */
function cellWords(table: number, row: number, column: number): string {
  const count = 1 + ((table * 7 + row * 13 + column * 17) % MAX_WORDS);
  return Array.from(
    { length: count },
    (_, word) => WORDS[(table + row * 3 + column * 5 + word) % WORDS.length]
  ).join(" ");
}

/** The spec: 20 tables of 10 columns and 20 body rows, each after a line that names it. */
function twentyTables(): string {
  return Array.from({ length: TABLES }, (_, table) => {
    const header = Array.from({ length: COLUMNS }, (_, column) => `T${table + 1} C${column + 1}`);
    const rows = Array.from({ length: ROWS }, (_, row) =>
      Array.from({ length: COLUMNS }, (_, column) => cellWords(table, row, column))
    );
    const lines = [header, header.map(() => "---"), ...rows].map((cells) => `|${cells.join("|")}|`);
    return `Table ${table + 1} of the release checks.\n\n${lines.join("\n")}\n`;
  }).join("\n");
}

// SLOW(>=2s): a spec of twenty 10x20 tables seeded, then seven cold loads of its live editor, each
// in a new page, each read until the 20th table is laid out with its frame's line.
test("draws twenty tables in the page load", async ({ context }) => {
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: twentyTables(),
    title: "Twenty tables of release checks",
  });

  const times: number[] = [];
  for (let load = 0; load < LOADS; load += 1) {
    const page = await context.newPage();
    try {
      await page.setViewportSize(DESKTOP);
      // Armed before the document's first script runs: each mutation reads the editor's tables,
      // and once the 20th is laid out, with its frame's line where a frame holds it, the frame
      // after it is read.
      await page.addInitScript(
        ({ tables }) => {
          const drawn = (): boolean => {
            const table = document.querySelectorAll(".milkdown table")[tables - 1];
            if (table === undefined || table.getBoundingClientRect().width === 0) return false;
            const frame = table.closest("[data-markdown-table-frame]");
            return (
              frame === null || frame.querySelector("[data-markdown-table-bar] button") !== null
            );
          };
          const observer = new MutationObserver(() => {
            if (!drawn()) return;
            observer.disconnect();
            requestAnimationFrame(() => {
              window.__twentyTablesDrawnAt = performance.now();
            });
          });
          observer.observe(document, { childList: true, subtree: true });
        },
        { tables: TABLES }
      );
      await page.goto(`/issues/${issue.key}/spec`);
      await expect(documentEditor(page).locator("table")).toHaveCount(TABLES, { timeout: 60_000 });
      const at = await page.waitForFunction(() => window.__twentyTablesDrawnAt, undefined, {
        timeout: 60_000,
      });
      const ms = (await at.jsonValue()) as number;
      expect(ms, `load ${load + 1} read no time`).toBeGreaterThan(0);
      times.push(Math.round(ms));
    } finally {
      await page.close();
    }
  }

  const fastest = Math.min(...times);
  console.log(`TWENTY TABLES DRAWN (ms) ${JSON.stringify({ fastest, times })}`);
  test.info().annotations.push({
    description: `times ${times.join(", ")} ms; fastest ${fastest} ms`,
    type: "twenty tables drawn",
  });
  expect(times).toHaveLength(LOADS);
});
