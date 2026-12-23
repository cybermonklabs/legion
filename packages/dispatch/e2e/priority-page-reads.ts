import type { Page, Request } from "@playwright/test";

export const ROW = "[data-issue-row]";

export const isIssueList = (url: string | URL) => new URL(url).pathname === "/api/v1/issues";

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

export const drawnKeys = (page: Page) =>
  page.locator(ROW).evaluateAll((rows) => rows.map((row) => row.getAttribute("data-issue-row")));

export async function recordFirstRowReads(
  page: Page,
  priority: string,
  sent: Request[]
): Promise<void> {
  await page.route(isIssueList, async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.searchParams.get("advances") !== priority) return route.fulfill({ json: [] });
    const place = sent.length;
    sent.push(request);
    const headers = await request.allHeaders();
    return route.continue({
      headers: { ...headers, "user-agent": `${headers["user-agent"] ?? ""}/${place}` },
    });
  });
}
