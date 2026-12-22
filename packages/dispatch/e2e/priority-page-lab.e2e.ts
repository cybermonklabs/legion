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
 *    in order: the first page and the whole read beside it, both let through to the server, each
 *    under the load's user agent followed by `/<place>`, and every other issue list read, the
 *    sidebar's pinned issues, answered with none, so the script finds each read's `elapsed_ms` in
 *    the access log by its own user agent;
 *  - `behind`: the places in `sent` of the reads whose rows the table's first rows are: the read
 *    whose answer came first, by the browser's clock, among those whose rows hold the rows drawn
 *    when the first row shows (the first page, unless the whole read answered first); with no row
 *    within 30 s, every read sent;
 *  - `firstRowMs`: the time from navigation to the first row shown, by this process's clock.
 *
 *  It reads a load, and closes its context, only once every read in `sent` has settled: its
 *  response and its body in, or the read failed. A read still out when the context closes is one
 *  the browser cut, which the server logs as closed by its client (499) in place of its own
 *  status, and the script fails a load on any read that did not answer 200 (`load_reads`).
 *
 *  One more context (`priority-page-lab/whole`) opens the page as it opens, on the open issues,
 *  waits until the table says every issue is in, sets the Assignee filter to
 *  `PRIORITY_PAGE_LAB_ASSIGNEE` and records whether it shows `PRIORITY_PAGE_LAB_ASSIGNED`, the last
 *  open issue in the server's order (a closed issue takes no assignee: 409 ISSUE_CLOSED). It then
 *  opens the page with every status (`w.nofilter=1`), waits again, sorts by Key, descending, and
 *  records the first row's key beside the highest key of the priority's issues, which it reads
 *  from the API 200 rows at a time: the highest number, the first in the server's order of two
 *  that share it, as the Key column sorts. A whole read that fails to load there fails the row,
 *  which the script reads as a run that cannot measure.
 *
 *  A third context (`priority-page-lab/waiting`) opens the page twice with a view already set:
 *  sorted by Key, descending, over every status (`w.nofilter=1&w.sort=-key`), and that sort with
 *  the Assignee filter set to `PRIORITY_PAGE_LAB_ASSIGNEE` (`w.f.assignee`). Where the page reads
 *  in pages, each load's whole read of the work is held in the browser until the table, drawn from
 *  the first page alone, has been read: the keys of the rows it draws (`held`), the words it says
 *  in place of rows (`says`) and the whole reads the browser held (`heldRequests`). They are then
 *  let through, and once every issue is in it records the rows drawn again (`after`). A table that
 *  sorts or filters the rows in so far draws a part of the result as
 *  the whole; this one draws no row and says it waits. It writes all of that as JSON to
 *  `PRIORITY_PAGE_LAB_OUT`; the script prints the check's lines from it.
 *
 *  @stack real its claim is the time the real server takes to answer the priority's first page
 *  and its whole read over R1's corpus, which the script's harness serves, and the script finds
 *  each read's `elapsed_ms` in that server's access log by its user agent */
import { writeFileSync } from "node:fs";
import { expect, type Page, type Request, test } from "@playwright/test";

import { drawnKeys, isIssueList, keysOf, ROW, recordFirstRowReads } from "./priority-page-reads";
import { settledState } from "./settled";
import { signIn } from "./users";

const out = process.env.PRIORITY_PAGE_LAB_OUT;
const priority = process.env.PRIORITY_PAGE_LAB_PRIORITY ?? "priority-01";
const loads = Number(process.env.PRIORITY_PAGE_LAB_LOADS ?? "20");
const assignee = process.env.PRIORITY_PAGE_LAB_ASSIGNEE ?? "";
const assigned = process.env.PRIORITY_PAGE_LAB_ASSIGNED ?? "";
const agentPrefix = "priority-page-lab";
const FIRST_ROW_MS = 30_000;
/** What the table says in place of rows while a view waits for the whole read
 *  (`IssuesTable`'s `waitingForRows`), and where a view matches no row. */
const WAITS_WORDS = "Filters and sorts apply once every issue is in.";
const NO_MATCH = "No issues match these filters.";

test("the priority page's first rows, the reads behind them, and the whole result", async ({
  browser,
}) => {
  test.skip(
    out === undefined,
    "only e2e/acceptance/priority-page-lab.sh runs this, over its corpus"
  );
  test.setTimeout(loads * (FIRST_ROW_MS + 15_000) + 900_000);
  const recorded: { agent: string; sent: string[]; behind: number[]; firstRowMs: number | null }[] =
    [];
  for (let n = 1; n <= loads; n++) {
    const agent = `${agentPrefix}/${n}`;
    const context = await browser.newContext({ userAgent: agent });
    await signIn(context, "alice");
    const page = await context.newPage();
    const sent: Request[] = [];
    await recordFirstRowReads(page, priority, sent);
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
    // The first rows come from the read whose answer the page had first among those whose rows
    // hold them: the first page, unless the whole read answered before it. Each answer's end is
    // its request's start plus its response's end, both by the browser's own clock. The loop
    // waits for each read the page sent to settle, so none is still out when the context closes.
    const holding: { index: number; end: number }[] = [];
    for (const [index, request] of sent.entries()) {
      const response = await request.response();
      const keys = response === null ? [] : await response.json().then(keysOf, () => []);
      if (firstRowMs !== null && !keys.some((key) => shown.has(key))) continue;
      const { startTime, responseEnd } = request.timing();
      holding.push({
        index,
        end: responseEnd < 0 ? Number.POSITIVE_INFINITY : startTime + responseEnd,
      });
    }
    const firstEnd = Math.min(...holding.map(({ end }) => end));
    const behind = holding
      .filter(({ end }) => firstRowMs === null || end === firstEnd)
      .map(({ index }) => index);
    recorded.push({ agent, sent: sent.map((request) => request.url()), behind, firstRowMs });
    await context.close();
  }

  const context = await browser.newContext({ userAgent: `${agentPrefix}/whole` });
  await signIn(context, "alice");
  const page = await context.newPage();
  // The table says every issue is in once its notice of the rest goes. A page that draws no row
  // within the wait, as one whose first read the server refuses, shows neither whole-result row.
  // A whole read that fails ends the notice too, with the table's alert in its place: the rows in
  // are then not every issue, and the run cannot measure the whole result.
  const everyIssueIn = async (on: Page = page) => {
    try {
      await on.locator(ROW).first().waitFor({ timeout: 60_000 });
    } catch {
      return false;
    }
    await expect(on.getByText(/Loading the rest of the issues/)).toHaveCount(0, {
      timeout: 180_000,
    });
    const failed = on.getByRole("alert").filter({ hasText: /Could not load (closed )?issues\./ });
    // The render that ends the notice draws this alert where the whole read failed, so one read holds.
    if ((await failed.count()) > 0)
      throw new Error(
        `the whole read of ${priority}'s issues did not load: ${await failed.first().innerText()}`
      );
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
    // the table holds, so a table that holds only its first page may offer no such option: then
    // the filter cannot show the issue either.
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

  // While the whole read is out: two loads whose address already sets a sort, and a filter beside
  // it, each with its whole read of the work held in the browser until the table has been read.
  const waitingContext = await browser.newContext({ userAgent: `${agentPrefix}/waiting` });
  await signIn(waitingContext, "alice");
  const waitingPage = await waitingContext.newPage();
  let later = Promise.withResolvers<void>();
  let heldRequests = 0;
  await waitingPage.route(isIssueList, async (route) => {
    const url = new URL(route.request().url());
    // The whole read of the work, the one read of it that names no `limit`: held in the paged
    // form so the table is read with its first page alone. The whole form's first read is it.
    if (
      process.env.READS_WHOLE !== "1" &&
      url.searchParams.get("advances") === priority &&
      !url.searchParams.has("limit")
    ) {
      heldRequests += 1;
      await later.promise;
    }
    return route.continue();
  });
  const whileLoading = async (search: string) => {
    later = Promise.withResolvers<void>();
    heldRequests = 0;
    await waitingPage.goto(`/priorities/${priority}${search}`);
    const waits = waitingPage.getByText(WAITS_WORDS, { exact: true });
    const nothing = waitingPage.getByText(NO_MATCH, { exact: true });
    let held: (string | null)[] = [];
    let says: string | null = null;
    try {
      // The table drawn from the first page alone, its whole read held: rows, or words in their
      // place.
      await waitingPage.locator(ROW).first().or(waits).or(nothing).waitFor({ timeout: 60_000 });
      if (process.env.READS_WHOLE !== "1") {
        // Observe after the route actually holds a request, not merely after the first render.
        // Record zero on timeout; the driver decides error precedence against earlier defects.
        try {
          await expect.poll(() => heldRequests, { timeout: 10_000 }).toBeGreaterThan(0);
        } catch {
          // A zero count remains evidence that this case did not exercise a hold.
        }
      }
      // What the table shows in place of the held whole read, once it has settled on one state:
      // its words that it waits, its words that nothing matches, or rows.
      const drawn = await settledState("the table while the whole read is held", [
        ["waits", waits],
        ["nothing", nothing],
        ["rows", waitingPage.locator(ROW).first()],
      ]);
      says = drawn === "waits" ? WAITS_WORDS : drawn === "nothing" ? NO_MATCH : null;
      held = await drawnKeys(waitingPage);
    } catch {
      // Neither rows nor words within the wait: `held` stays empty and `says` null.
    } finally {
      later.resolve();
    }
    const after = (await everyIssueIn(waitingPage)) ? await drawnKeys(waitingPage) : [];
    return { held, says, after, heldRequests };
  };
  const sorted = await whileLoading("?w.nofilter=1&w.sort=-key");
  const filtered = await whileLoading(`?w.sort=-key&w.f.assignee=${encodeURIComponent(assignee)}`);
  await waitingContext.close();
  writeFileSync(
    out ?? "",
    JSON.stringify({
      loads: recorded,
      whole: { assigneeShown, first, highest: highest?.key },
      waiting: { sorted, filtered },
    })
  );
});
