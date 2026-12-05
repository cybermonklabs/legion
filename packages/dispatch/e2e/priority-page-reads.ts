/** What the browser runs of the checks c-paged-page (`priority-page-lab.e2e.ts`) and
 *  c-paged-page-production (`priority-page-production.e2e.ts`) share: how a load's issue list
 *  reads are told apart, held to the reads behind its first rows, and matched to the rows the
 *  table draws. This module holds no row. */
import type { Page, Request } from "@playwright/test";

/** The rows of the priority page's work table. */
export const ROW = "[data-issue-row]";

/** Whether `url` is a read of the issue list itself, not of one issue. */
export const isIssueList = (url: string | URL) => new URL(url).pathname === "/api/v1/issues";

/** The keys an issue list answer holds, whether the plain list or a page of it. */
export function keysOf(body: unknown): string[] {
  const rows = Array.isArray(body)
    ? body
    : body !== null && typeof body === "object" && "issues" in body && Array.isArray(body.issues)
      ? body.issues
      : [];
  return rows.flatMap((row: unknown) =>
    row !== null && typeof row === "object" && "key" in row ? [String(row.key)] : []
  );
}

/** The keys of the rows the table draws now, top first. */
export const drawnKeys = (page: Page) =>
  page.locator(ROW).evaluateAll((rows) => rows.map((row) => row.getAttribute("data-issue-row")));

/** Holds `page`'s issue list reads to those of `priority`'s work behind a load's first rows, each
 *  recorded in `sent` in the order the page sent it, so the access log's issue list lines of the
 *  load's user agent are exactly these reads: no later page of the work (`offset` over 0) leaves
 *  the browser, and every other issue list read is answered here with none. */
export async function holdToFirstRowReads(
  page: Page,
  priority: string,
  sent: Request[]
): Promise<void> {
  await page.route(isIssueList, async (route) => {
    const url = new URL(route.request().url());
    // The sidebar's pinned issues (`?pinned=true`) are an issue list read too, which can hold some
    // of the work's keys and would share the load's log lines.
    if (url.searchParams.get("advances") !== priority) return route.fulfill({ json: [] });
    if (Number(url.searchParams.get("offset") ?? "0") > 0) return route.abort();
    sent.push(route.request());
    return route.continue();
  });
}
