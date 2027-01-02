/** @stack real The measured navigations open a live document editor and a stored comment in Conversation. */
import { createComment, createIssue, createProject } from "./api";
import { documentEditor } from "./editor";
import { expect, test } from "./test";

test.use({ trace: { mode: "retain-on-first-failure", screenshots: false, snapshots: false } });

const viewport = { height: 900, width: 1652 };
const tableCount = 20;
const columnCount = 10;
const rowCount = 20;
const loadCount = 7;
const vocabulary =
  "check cache gate traffic ledger mirror replay build night region deploy branch record signal window harbor".split(
    " "
  );

function twentyTables(): string {
  return Array.from({ length: tableCount }, (_, table) => {
    const header = Array.from(
      { length: columnCount },
      (_, column) => `T${table + 1} C${column + 1}`
    );
    const rows = Array.from({ length: rowCount }, (_, row) =>
      header.map((_, column) => {
        const length = 1 + ((table * 7 + row * 13 + column * 17) % 30);
        return Array.from(
          { length },
          (_, word) => vocabulary[(table + row * 3 + column * 5 + word) % vocabulary.length]
        ).join(" ");
      })
    );
    const lines = [header, header.map(() => "---"), ...rows];
    return `Table ${table + 1} of the release checks.\n\n${lines.map((cells) => `|${cells.join("|")}|`).join("\n")}\n`;
  }).join("\n");
}

declare global {
  interface Window {
    __twentyTablesDrawnAt?: number;
    __twentyCommentTablesDraw?: { ms: number; oppositeModeReady: boolean };
  }
}

// SLOW(>=2s): seven cold document navigations through a live editor containing 4,000 body cells.
test("draws twenty tables in the page load", async ({ context }, info) => {
  test.skip(info.project.name !== "chromium-alone", "the timing comparison uses Chromium alone");
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: twentyTables(),
    title: "Twenty tables",
  });
  const base = process.env.MARKDOWN_TABLE_TIMING_BASE === "1";
  const times: number[] = [];
  for (let load = 0; load < loadCount; load += 1) {
    const page = await context.newPage();
    try {
      await page.setViewportSize(viewport);
      await page.addInitScript(
        ({ count, baseMode }) => {
          const isDrawn = (): boolean => {
            const table = document.querySelectorAll(".milkdown .ProseMirror table")[count - 1];
            if (table === undefined) return false;
            const frame = table.closest("[data-markdown-table-frame]");
            if (
              baseMode ? frame !== null : !frame?.querySelector("[data-markdown-table-bar] button")
            ) {
              return false;
            }
            return table.getBoundingClientRect().width > 0;
          };
          const observer = new MutationObserver(() => {
            if (!isDrawn()) return;
            observer.disconnect();
            requestAnimationFrame(() => {
              window.__twentyTablesDrawnAt = performance.now();
            });
          });
          observer.observe(document, { childList: true, subtree: true });
        },
        { count: tableCount, baseMode: base }
      );
      await page.goto(`/issues/${issue.key}/spec`);
      await expect(documentEditor(page).locator("table")).toHaveCount(tableCount, {
        timeout: 60_000,
      });
      const entry = await page.waitForFunction(() => window.__twentyTablesDrawnAt, undefined, {
        timeout: 60_000,
      });
      const ms = await entry.jsonValue();
      expect(ms, `load ${load + 1}`).toBeGreaterThan(0);
      times.push(ms ?? 0);
    } finally {
      await page.close();
    }
  }
  expect(times).toHaveLength(loadCount);
  console.log(`TWENTY TABLES DRAWN (ms) ${JSON.stringify({ fastest: Math.min(...times), times })}`);
});

// SLOW(>=2s): seven cold Conversation navigations to a comment containing 4,000 body cells.
test("draws twenty tables in a comment", async ({ context }, info) => {
  test.skip(info.project.name !== "chromium-alone", "the timing comparison uses Chromium alone");
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Twenty tables in a comment" });
  const comment = await createComment(issue.key, { body: twentyTables() });
  const tableSelector = `#issue-conversation-panel [data-turn="comment:${comment.id}"] .dispatch-markdown table`;
  const base = process.env.MARKDOWN_TABLE_TIMING_BASE === "1";
  const times: number[] = [];
  for (let load = 0; load < loadCount; load += 1) {
    const page = await context.newPage();
    try {
      await page.setViewportSize(viewport);
      await page.addInitScript(
        ({ baseMode, columns, count, rows, selector }) => {
          const lastCompleteTable = (): HTMLTableElement | undefined => {
            const tables = document.querySelectorAll<HTMLTableElement>(selector);
            const table = tables[count - 1];
            return tables.length === count &&
              table?.rows.length === rows + 1 &&
              table.rows[rows]?.cells.length === columns
              ? table
              : undefined;
          };
          const matchesMode = (table: HTMLTableElement, baseMode: boolean): boolean => {
            const frame = table.closest("[data-markdown-table-frame]");
            return baseMode
              ? frame === null
              : Boolean(frame?.querySelector("[data-markdown-table-bar] button"));
          };
          let frameQueued = false;
          const observer = new MutationObserver(() => {
            if (frameQueued) return;
            const table = lastCompleteTable();
            if (table === undefined || !matchesMode(table, baseMode)) return;
            frameQueued = true;
            requestAnimationFrame(() => {
              frameQueued = false;
              const last = lastCompleteTable();
              if (
                last === undefined ||
                !matchesMode(last, baseMode) ||
                last.getBoundingClientRect().width <= 0
              ) {
                return;
              }
              window.__twentyCommentTablesDraw = {
                ms: performance.now(),
                oppositeModeReady: matchesMode(last, !baseMode),
              };
              observer.disconnect();
            });
          });
          observer.observe(document, { childList: true, subtree: true });
        },
        {
          baseMode: base,
          columns: columnCount,
          count: tableCount,
          rows: rowCount,
          selector: tableSelector,
        }
      );
      await page.goto(`/issues/${issue.key}/comments/${comment.id}`);
      await expect(page.locator(tableSelector)).toHaveCount(tableCount, { timeout: 60_000 });
      const entry = await page.waitForFunction(() => window.__twentyCommentTablesDraw, undefined, {
        timeout: 60_000,
      });
      const draw = await entry.jsonValue();
      expect(draw?.oppositeModeReady, `load ${load + 1} in the opposite timing mode`).toBe(false);
      const ms = draw?.ms ?? 0;
      expect(ms, `load ${load + 1}`).toBeGreaterThan(0);
      times.push(ms);
    } finally {
      await page.close();
    }
  }
  expect(times).toHaveLength(loadCount);
  console.log(
    `TWENTY COMMENT TABLES DRAWN (ms) ${JSON.stringify({ fastest: Math.min(...times), mode: base ? "base" : "head", times })}`
  );
});
