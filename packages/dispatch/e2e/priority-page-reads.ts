/** What the browser run of the check c-paged-page (`priority-page-lab.e2e.ts`) reads of a load:
 *  how its issue list reads are told apart, held to the reads behind its first rows, and matched
 *  to the rows the table draws. This module holds no row. */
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
 *  load's user agent are exactly these reads. Where `holdsWhole`, the page reads its first page
 *  beside one whole read, and that whole read (the read of the work naming no `limit`) never
 *  leaves the browser: its rows would otherwise count as rows behind the first rows. Every other
 *  issue list read is answered here with none. */
export async function holdToFirstRowReads(
  page: Page,
  priority: string,
  sent: Request[],
  holdsWhole: boolean
): Promise<void> {
  await page.route(isIssueList, async (route) => {
    const url = new URL(route.request().url());
    // The sidebar's pinned issues (`?pinned=true`) are an issue list read too, which can hold some
    // of the work's keys and would share the load's log lines.
    if (url.searchParams.get("advances") !== priority) return route.fulfill({ json: [] });
    if (holdsWhole && !url.searchParams.has("limit")) return new Promise<void>(() => {});
    sent.push(route.request());
    return route.continue();
  });
}
