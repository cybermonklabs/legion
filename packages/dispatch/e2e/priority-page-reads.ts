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

/** Records `page`'s issue list reads of `priority`'s work behind a load's first rows in `sent`, in
 *  the order the page sent them, and lets each reach the server as the page sends it - the first
 *  page and the whole read beside it - under a user agent of its own, the page's followed by
 *  `/<place>` (its place in `sent`), so the access log line of each read is found by its place
 *  whatever order the server answers them in. Every other issue list read, the sidebar's pinned
 *  issues, is answered here with none. */
export async function holdToFirstRowReads(
  page: Page,
  priority: string,
  sent: Request[]
): Promise<void> {
  await page.route(isIssueList, async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    // The sidebar's pinned issues (`?pinned=true`) are an issue list read too, which can hold some
    // of the work's keys and would share the load's log lines.
    if (url.searchParams.get("advances") !== priority) return route.fulfill({ json: [] });
    const place = sent.length;
    sent.push(request);
    const headers = await request.allHeaders();
    return route.continue({
      headers: { ...headers, "user-agent": `${headers["user-agent"] ?? ""}/${place}` },
    });
  });
}
