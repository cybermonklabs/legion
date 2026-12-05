/** The browser run of the check c-paged-page-production, which
 *  `e2e/acceptance/priority-page-production.sh` starts against the deployed Dispatch: its claim is
 *  the time production takes to answer the read the priority page draws its first rows from, so it
 *  runs one row at a time in chromium-alone, and only where the script names its output
 *  (`PRIORITY_PAGE_PRODUCTION_OUT`); every other run skips it, since no other run reaches a
 *  deployment.
 *
 *  It loads `<PRIORITY_PAGE_PRODUCTION_URL>/priorities/<PRIORITY_PAGE_PRODUCTION_PRIORITY>` up to
 *  `PRIORITY_PAGE_PRODUCTION_LOADS` times, one at a time, each in a fresh context that sends the
 *  agent bearer of `PRIORITY_PAGE_PRODUCTION_TOKEN_FILE` as an `Authorization` header on every
 *  request (`extraHTTPHeaders`) and `User-Agent: <PRIORITY_PAGE_PRODUCTION_AGENT>`. The first load
 *  checks that the page is signed in, and records `signedIn: false` and stops at the sign-in
 *  screen. It lets no later page (`offset` over 0) leave the browser, so the access log's issue
 *  list lines of the agent are the reads the first rows come from. For each load it records how many
 *  issue list reads it sent (`sent`), how many of them hold the first rows drawn (`behind`), the
 *  `limit` each of those named (`limits`, null for none), the longest of their times by the
 *  browser's own clock (`readMs`, the request's `responseEnd`), and the time from navigation to the
 *  first row (`firstRowMs`). It stops once `PRIORITY_PAGE_PRODUCTION_STOP_AFTER` loads took more
 *  than `PRIORITY_PAGE_PRODUCTION_SLOW_MS` for that read (`stopped`, the loads sent). */
import { readFileSync, writeFileSync } from "node:fs";
import { type Request, test } from "@playwright/test";

const out = process.env.PRIORITY_PAGE_PRODUCTION_OUT;
const origin = process.env.PRIORITY_PAGE_PRODUCTION_URL ?? "";
const priority = process.env.PRIORITY_PAGE_PRODUCTION_PRIORITY ?? "";
const agent = process.env.PRIORITY_PAGE_PRODUCTION_AGENT ?? "";
const tokenFile = process.env.PRIORITY_PAGE_PRODUCTION_TOKEN_FILE ?? "";
const loads = Number(process.env.PRIORITY_PAGE_PRODUCTION_LOADS ?? "200");
const stopAfter = Number(process.env.PRIORITY_PAGE_PRODUCTION_STOP_AFTER ?? "21");
const slowMs = Number(process.env.PRIORITY_PAGE_PRODUCTION_SLOW_MS ?? "1000");
const ROW = "[data-issue-row]";
const FIRST_ROW_MS = 60_000;

/** Whether `url` is a read of the issue list itself, not of one issue. */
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

test("the deployed priority page's first rows and the reads behind them", async ({ browser }) => {
  test.skip(out === undefined, "only e2e/acceptance/priority-page-production.sh runs this");
  test.setTimeout(loads * (FIRST_ROW_MS + 10_000) + 120_000);
  const bearer = readFileSync(tokenFile, "utf8").trim();
  const recorded: {
    sent: number;
    behind: number;
    limits: (number | null)[];
    readMs: number;
    firstRowMs: number | null;
  }[] = [];
  let signedIn = true;
  let slow = 0;
  let stopped: number | null = null;
  for (let n = 1; n <= loads; n++) {
    const context = await browser.newContext({
      extraHTTPHeaders: { Authorization: `Bearer ${bearer}` },
      userAgent: agent,
    });
    const page = await context.newPage();
    const sent: Request[] = [];
    const answers = new Map<Request, Promise<string[]>>();
    await page.route(isIssueList, async (route) => {
      const url = new URL(route.request().url());
      // The sidebar's pinned issues (`?pinned=true`) are an issue list read too, which can hold
      // some of the work's keys and would share the probe's log lines: it is answered here with
      // none, so only the table's own reads reach production.
      if (url.searchParams.get("advances") !== priority) return route.fulfill({ json: [] });
      if (Number(url.searchParams.get("offset") ?? "0") > 0) return route.abort();
      sent.push(route.request());
      return route.continue();
    });
    page.on("response", (response) => {
      if (isIssueList(response.url()))
        answers.set(
          response.request(),
          response.finished().then(
            () => response.json().then(keysOf, () => []),
            () => []
          )
        );
    });
    const start = Date.now();
    await page.goto(`${origin}/priorities/${encodeURIComponent(priority)}`);
    const row = page.locator(ROW).first();
    const signIn = page.getByRole("link", { name: "Sign in with Google" });
    let firstRowMs: number | null = null;
    try {
      await row.or(signIn).waitFor({ timeout: FIRST_ROW_MS });
      if (await signIn.isVisible()) {
        signedIn = false;
        await context.close();
        break;
      }
      firstRowMs = Date.now() - start;
    } catch {
      firstRowMs = null;
    }
    const shown = new Set(
      firstRowMs === null
        ? []
        : await page
            .locator(ROW)
            .evaluateAll((rows) => rows.map((drawn) => drawn.getAttribute("data-issue-row")))
    );
    const behind: Request[] = [];
    for (const request of sent) {
      const keys = (await answers.get(request)) ?? [];
      if (firstRowMs === null || keys.some((key) => shown.has(key))) behind.push(request);
    }
    const readMs = Math.max(0, ...behind.map((request) => request.timing().responseEnd));
    recorded.push({
      sent: sent.length,
      behind: behind.length,
      limits: behind.map((request) => {
        const limit = new URL(request.url()).searchParams.get("limit");
        return limit === null ? null : Number(limit);
      }),
      readMs,
      firstRowMs,
    });
    await context.close();
    if (readMs > slowMs) slow += 1;
    if (slow >= stopAfter) {
      stopped = n;
      break;
    }
  }
  writeFileSync(out ?? "", JSON.stringify({ signedIn, stopped, loads: recorded }));
});
