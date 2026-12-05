/** The browser run of the check c-paged-page, which `e2e/acceptance/priority-page-lab.sh` starts
 *  over R1's corpus served by a harness it brought up: its claim is the time the priority page
 *  takes to draw its first rows and the reads those rows come from, so it runs one row at a time
 *  in chromium-alone, against a stack that is not reset, as `visual.e2e.ts` runs.
 *
 *  The one row skips itself unless the script names its output (`PRIORITY_PAGE_LAB_OUT`): no
 *  other run serves the corpus it reads. It opens `/priorities/<id>` in `PRIORITY_PAGE_LAB_LOADS`
 *  fresh contexts, one at a time, each signed in as alice with `User-Agent: priority-page-lab/<n>`.
 *  For each load it records:
 *  - `sent`: each read of the priority's work (`GET /api/v1/issues?advances=<id>`) the page sent,
 *    in order. It lets no later page of it (`offset` over 0) leave the browser, and answers every
 *    other issue list read, the sidebar's pinned issues, with none, so the access log's issue list
 *    lines of the load's user agent are exactly these reads, in this order, and the script reads
 *    their `elapsed_ms` by their place;
 *  - `behind`: the places in `sent` of the reads whose rows the table's first rows are, the rows
 *    drawn when the first row shows; with no row within 30 s, every read sent;
 *  - `firstRowMs`: the time from navigation to the first row shown, by this process's clock.
 *
 *  One more context (`priority-page-lab/whole`) opens the page as it opens, on the open issues,
 *  waits until the table says every issue is in, sets the Assignee filter to
 *  `PRIORITY_PAGE_LAB_ASSIGNEE` and records whether it shows `PRIORITY_PAGE_LAB_ASSIGNED`, the last
 *  open issue in the server's order (a closed issue takes no assignee: 409 ISSUE_CLOSED). It then
 *  opens the page with every status (`w.nofilter=1`), waits again, sorts by Key, descending, and
 *  records the first row's key beside the highest key of the priority's issues, which it reads
 *  from the API 200 rows at a time: the highest number, the first in the server's order of two
 *  that share it, as the Key column sorts. It writes all of that as JSON to
 *  `PRIORITY_PAGE_LAB_OUT`; the script prints the check's lines from it. */
import { writeFileSync } from "node:fs";
import { expect, type Page, type Request, test } from "@playwright/test";

import { signIn } from "./users";

const out = process.env.PRIORITY_PAGE_LAB_OUT;
const priority = process.env.PRIORITY_PAGE_LAB_PRIORITY ?? "priority-01";
const loads = Number(process.env.PRIORITY_PAGE_LAB_LOADS ?? "20");
const assignee = process.env.PRIORITY_PAGE_LAB_ASSIGNEE ?? "";
const assigned = process.env.PRIORITY_PAGE_LAB_ASSIGNED ?? "";
const agentPrefix = "priority-page-lab";
const ROW = "[data-issue-row]";
const FIRST_ROW_MS = 30_000;

/** Whether `request` is a read of the issue list itself, not of one issue. */
const isIssueList = (url: string | URL) => new URL(url).pathname === "/api/v1/issues";

/** The keys an issue list answer holds, whether the plain list or a page of it. */
function keysOf(body: unknown): string[] {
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
const drawnKeys = (page: Page) =>
  page.locator(ROW).evaluateAll((rows) => rows.map((row) => row.getAttribute("data-issue-row")));

test("the priority page's first rows, the reads behind them, and the whole result", async ({
  browser,
}) => {
  test.skip(
    out === undefined,
    "only e2e/acceptance/priority-page-lab.sh runs this, over its corpus"
  );
  test.setTimeout(loads * (FIRST_ROW_MS + 15_000) + 300_000);
  const recorded: { agent: string; sent: string[]; behind: number[]; firstRowMs: number | null }[] =
    [];
  for (let n = 1; n <= loads; n++) {
    const agent = `${agentPrefix}/${n}`;
    const context = await browser.newContext({ userAgent: agent });
    await signIn(context, "alice");
    const page = await context.newPage();
    const sent: Request[] = [];
    const answers = new Map<Request, Promise<string[]>>();
    await page.route(isIssueList, async (route) => {
      const url = new URL(route.request().url());
      // The sidebar's pinned issues (`?pinned=true`) are an issue list read too, which holds some
      // of the work's keys and would share the load's log lines: it is answered here with none.
      if (url.searchParams.get("advances") !== priority) return route.fulfill({ json: [] });
      if (Number(url.searchParams.get("offset") ?? "0") > 0) return route.abort();
      sent.push(route.request());
      return route.continue();
    });
    page.on("response", (response) => {
      if (!isIssueList(response.url())) return;
      answers.set(
        response.request(),
        response.json().then(keysOf, () => [])
      );
    });
    const start = Date.now();
    await page.goto(`/priorities/${priority}`);
    let firstRowMs: number | null = null;
    try {
      await page.locator(ROW).first().waitFor({ timeout: FIRST_ROW_MS });
      firstRowMs = Date.now() - start;
    } catch {
      firstRowMs = null;
    }
    const shown = new Set(firstRowMs === null ? [] : await drawnKeys(page));
    const behind: number[] = [];
    for (const [index, request] of sent.entries()) {
      const keys = (await answers.get(request)) ?? [];
      if (firstRowMs === null || keys.some((key) => shown.has(key))) behind.push(index);
    }
    recorded.push({ agent, sent: sent.map((request) => request.url()), behind, firstRowMs });
    await context.close();
  }

  const context = await browser.newContext({ userAgent: `${agentPrefix}/whole` });
  await signIn(context, "alice");
  const page = await context.newPage();
  // The table says every issue is in once its notice of the rest goes. A page that draws no row
  // within the wait, as one whose first read the server refuses, shows neither whole-result row.
  const everyIssueIn = async () => {
    try {
      await page.locator(ROW).first().waitFor({ timeout: 60_000 });
    } catch {
      return false;
    }
    await expect(page.getByText(/Loading the rest of the issues/)).toHaveCount(0, {
      timeout: 180_000,
    });
    return true;
  };
  let assigneeShown = false;
  await page.goto(`/priorities/${priority}`);
  if (await everyIssueIn()) {
    await page.getByRole("button", { name: "Columns" }).click();
    await page.getByRole("checkbox", { name: "Assignee" }).check();
    await page.keyboard.press("Escape");
    await page.getByRole("button", { name: /^Filter Assignee/ }).click();
    // The assignee's option, named by the login and then its count (`ColumnFilter`): a name
    // holding the login, which no other option's does. The filter offers the values of the rows
    // the table holds, so a table that holds only some pages may offer no such option: then the
    // filter cannot show the issue either.
    const option = page
      .getByRole("listbox", { name: "Assignee options" })
      .getByRole("option", { name: assignee });
    try {
      await option.click({ timeout: 10_000 });
      await page.keyboard.press("Escape");
      await expect.poll(() => drawnKeys(page), { timeout: 10_000 }).toEqual([assigned]);
      assigneeShown = true;
    } catch {
      assigneeShown = false;
    }
  }
  let first: string | null = null;
  await page.goto(`/priorities/${priority}?w.nofilter=1`);
  if (await everyIssueIn()) {
    const key = page.getByRole("button", { name: /^Key\b/ });
    await key.click();
    await key.click();
    await expect(page.getByRole("columnheader", { name: /^Key/ })).toHaveAttribute(
      "aria-sort",
      "descending"
    );
    first = (await drawnKeys(page))[0] ?? null;
  }
  // The highest key of the priority's issues, read from the API 200 rows at a time.
  let highest: { key: string; number: number } | null = null;
  for (let offset = 0; ; ) {
    const answer = await context.request.get(
      `/api/v1/issues?advances=${encodeURIComponent(priority)}&limit=200&offset=${offset}`
    );
    expect(answer.status(), "a page of the priority's issues").toBe(200);
    const body = (await answer.json()) as { issues: { key: string }[]; total: number };
    for (const { key: issueKey } of body.issues) {
      const number = Number(issueKey.slice(issueKey.lastIndexOf("-") + 1));
      if (highest === null || number > highest.number) highest = { key: issueKey, number };
    }
    offset += body.issues.length;
    if (body.issues.length === 0 || offset >= body.total) break;
  }
  await context.close();
  writeFileSync(
    out ?? "",
    JSON.stringify({ loads: recorded, whole: { assigneeShown, first, highest: highest?.key } })
  );
});
