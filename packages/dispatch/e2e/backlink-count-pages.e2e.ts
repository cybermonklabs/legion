/**
 * Browser checks for `c-page` (plan section 11): both issue pages (today's and the new page) and
 * the Inbox over the production-sized corpus (`SHAPEA`..`SHAPEJ`, each with large issue
 * `SHAPEx-1`).
 *
 * Every row is tagged `@corpus @phone` so both `chromium` (1440 px) and `iphone` (390 px) run it,
 * skips unless `DISPATCH_E2E_CORPUS=1`, imports `test` from `./corpus-test` (no database reset),
 * and asserts its viewport width first. Each group's title is distinct so `--grep '<group title>'`
 * selects exactly one group.
 */

import { readFileSync } from "node:fs";

import {
  baseUrl,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  requestApproval,
  userHeaders,
} from "./api";
import { AWAITED_SAVE_ROWS, awaitedSaveCases, type IssuePageKind } from "./awaited-saves";
import {
  CORPUS_ISSUES,
  type CorpusFixture,
  corpusHostOf,
  expect,
  type Page,
  queryQNull,
  readStoredCounts,
  type TestInfo,
  test,
} from "./corpus-test";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expectLoadSettled, watchApiRequests } from "./traffic";

const PRIMARY_ISSUE = CORPUS_ISSUES[0] ?? "SHAPEA-1";
const PRIMARY_HOST = corpusHostOf(PRIMARY_ISSUE);
const AWAITED_SAVE_RUNS = 10;

interface LayoutShiftWindow extends Window {
  __dispatchCls?: number;
}

/** Sets 1440x900 under `chromium` (whose Desktop Chrome default is 1280 px), leaves `iphone` at
 *  390 px, and fails if the active viewport width does not match the project's width. */
async function assertProjectViewport(page: Page, testInfo: TestInfo): Promise<number> {
  if (testInfo.project.name === "chromium") {
    await page.setViewportSize({ height: 900, width: 1440 });
  }
  const expectedWidth = testInfo.project.name === "iphone" ? 390 : 1440;
  const size = page.viewportSize();
  expect(
    size?.width,
    `expected viewport width ${expectedWidth} for project ${testInfo.project.name}`
  ).toBe(expectedWidth);
  return expectedWidth;
}

/** Opens either today's page or the new page for `issueKey` (or a sub-path under it) and waits
 *  for its first load to draw. */
async function openIssueOnPage(
  page: Page,
  issueKey: string,
  pageKind: IssuePageKind,
  subpath = ""
): Promise<void> {
  if (pageKind === "new") {
    await withIssuePage(page.context(), "alice");
  }
  const path = `/issues/${issueKey}${subpath}`;
  if (pageKind === "new") {
    await gotoIssue(page, path);
  } else {
    await page.goto(path);
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  }
}

/** The reads among `requests` of the issue's own Referenced by list
 *  (`GET /api/v1/references?to=dispatch://<issueKey>`, with no `kind`). Every other read under
 *  `/api/v1/references` is not that list: a reference written in the issue's documents or
 *  comments, which the page resolves to draw it; a read of one kind of link to the issue, such as
 *  `kind=blocked_by`, the issues it blocks; and `/api/v1/references/questions`. */
function issueListReads(
  requests: readonly { readonly path: string }[],
  issueKey: string
): readonly string[] {
  return requests
    .map((request) => request.path)
    .filter((path) => {
      const url = new URL(path, "http://reads.invalid");
      if (url.pathname !== "/api/v1/references" || url.searchParams.has("kind")) return false;
      return new RegExp(`^dispatch://${issueKey}/?$`).test(url.searchParams.get("to") ?? "");
    });
}

/** Reads the server's `elapsed_ms` for the most recent access-log line matching `pathMatch` when
 *  `DISPATCH_E2E_SERVER_LOG` is provided by the Job; returns `undefined` when no log file path is
 *  configured so the caller falls back to response timing. */
function readServerElapsedMsFromLog(pathMatch: string, afterOffset: number): number | undefined {
  const logPath = process.env.DISPATCH_E2E_SERVER_LOG;
  if (!logPath) return undefined;
  const content = readFileSync(logPath, "utf8").slice(afterOffset);
  const lines = content.split("\n").filter((line) => line.includes(pathMatch));
  const last = lines.at(-1);
  if (last === undefined) return undefined;
  const match = /\belapsed_ms=(\d+)\b/.exec(last);
  return match === null ? undefined : Number.parseInt(match[1] ?? "", 10);
}

function logByteLength(): number {
  const logPath = process.env.DISPATCH_E2E_SERVER_LOG;
  if (!logPath) return 0;
  return readFileSync(logPath, "utf8").length;
}

/** Calls `DELETE /api/v1/_test/backlink-hold` and asserts 204. */
async function releaseBacklinkHold(): Promise<void> {
  const headers = await userHeaders("alice");
  const response = await fetch(`${baseUrl}/api/v1/_test/backlink-hold`, {
    headers,
    method: "DELETE",
  });
  expect(response.status, "DELETE /api/v1/_test/backlink-hold must answer 204").toBe(204);
}

/** Measures the bounding box of the count box inside today's header pill or the new margin. */
async function countBoxRect(
  page: Page,
  variant: "margin" | "pill"
): Promise<{ height: number; width: number }> {
  const box = page.locator(
    `[data-referenced-by-control="${variant}"] [data-referenced-by-count-box]`
  );
  await expect(box).toBeVisible();
  const rect = await box.boundingBox();
  expect(rect, `count box for ${variant} must have a bounding box`).not.toBeNull();
  return { height: rect?.height ?? 0, width: rect?.width ?? 0 };
}

// ---------------------------------------------------------------------------
// 1. Timing case (runs on head and against main as negative control)
// ---------------------------------------------------------------------------

test.describe("the issue read is within 200 ms at the server", () => {
  test.use({
    corpusCountState: process.env.DISPATCH_E2E_CORPUS_MAIN === "1" ? "any" : "stored",
  });

  test("the issue read is within 200 ms at the server @corpus @phone", async ({
    browser,
    page,
  }, testInfo) => {
    const width = await assertProjectViewport(page, testInfo);
    const results: Array<{ elapsedMs: number; page: IssuePageKind }> = [];

    for (const pageKind of ["today", "new"] as const) {
      const ctx = await browser.newContext({
        viewport: { height: width === 390 ? 844 : 900, width },
      });
      try {
        const signInRes = await ctx.request.get("/auth/_dev/signin?login=alice", {
          maxRedirects: 0,
        });
        expect(signInRes.status()).toBe(302);
        if (pageKind === "new") {
          await withIssuePage(ctx, "alice");
        }
        const tab = await ctx.newPage();
        await assertProjectViewport(tab, testInfo);
        const offset = logByteLength();
        const responsePromise = tab.waitForResponse(
          (res) =>
            res.request().method() === "GET" &&
            new URL(res.url()).pathname === `/api/v1/issues/${PRIMARY_ISSUE}`
        );
        await tab.goto(`/issues/${PRIMARY_ISSUE}`);
        const response = await responsePromise;
        expect(response.status()).toBe(200);
        const timing = response.request().timing();
        const fallbackMs = Math.max(0, timing.responseStart - timing.requestStart);
        const logMs = readServerElapsedMsFromLog(`/api/v1/issues/${PRIMARY_ISSUE}`, offset);
        const elapsedMs = logMs ?? fallbackMs;
        results.push({ elapsedMs, page: pageKind });
        console.log(
          JSON.stringify({
            check: "c-page:timing",
            elapsed_ms: elapsedMs,
            issue: PRIMARY_ISSUE,
            page: pageKind,
            source: logMs !== undefined ? "access_log" : "response_timing",
            width,
          })
        );
        expect(
          elapsedMs,
          `${pageKind} page issue read on ${PRIMARY_ISSUE} (${width}px) took ${elapsedMs} ms, want <= 200 ms`
        ).toBeLessThanOrEqual(200);
      } finally {
        await ctx.close();
      }
    }
    expect(results).toHaveLength(2);
  });
});

// ---------------------------------------------------------------------------
// 2. Each page's read carries its own form
// ---------------------------------------------------------------------------

test("each page's read carries its own form @corpus @phone", async ({
  browser,
  page,
}, testInfo) => {
  const width = await assertProjectViewport(page, testInfo);

  const checkForm = async (pageKind: IssuePageKind, expectedForm: "stored" | "stored_or_live") => {
    const ctx = await browser.newContext({
      viewport: { height: width === 390 ? 844 : 900, width },
    });
    try {
      const signInRes = await ctx.request.get("/auth/_dev/signin?login=alice", { maxRedirects: 0 });
      expect(signInRes.status()).toBe(302);
      if (pageKind === "new") await withIssuePage(ctx, "alice");
      const tab = await ctx.newPage();
      await assertProjectViewport(tab, testInfo);
      const reads = watchApiRequests(tab);
      await openIssueOnPage(tab, PRIMARY_ISSUE, pageKind);
      await expectLoadSettled(reads);

      const issueReads = reads.requests
        .filter((r) => r.method === "GET")
        .map((r) => new URL(r.path, "http://dispatch"))
        .filter((url) => url.pathname === `/api/v1/issues/${PRIMARY_ISSUE}`);
      expect(issueReads.length, `${pageKind} page must read ${PRIMARY_ISSUE}`).toBeGreaterThan(0);
      for (const url of issueReads) {
        expect(url.searchParams.get("referenced_by_count")).toBe(expectedForm);
      }
    } finally {
      await ctx.close();
    }
  };

  await checkForm("today", "stored_or_live");
  await checkForm("new", "stored");
});

// ---------------------------------------------------------------------------
// 3. Cold cache: whole app shell mounted (recents hook included), default + Dashboard
// ---------------------------------------------------------------------------

test("with a cold cache, no read of the page's issue leaves either page without its form @corpus @phone", async ({
  browser,
  page,
}, testInfo) => {
  const width = await assertProjectViewport(page, testInfo);
  const scenarios: readonly {
    readonly expectedForm: "stored" | "stored_or_live";
    readonly pageKind: IssuePageKind;
    readonly subpath: string;
  }[] = [
    { expectedForm: "stored_or_live", pageKind: "today", subpath: "" },
    { expectedForm: "stored_or_live", pageKind: "today", subpath: "/dashboard" },
    { expectedForm: "stored", pageKind: "new", subpath: "" },
    { expectedForm: "stored", pageKind: "new", subpath: "/dashboard" },
  ];

  for (const scenario of scenarios) {
    const ctx = await browser.newContext({
      viewport: { height: width === 390 ? 844 : 900, width },
    });
    try {
      const signInRes = await ctx.request.get("/auth/_dev/signin?login=alice", { maxRedirects: 0 });
      expect(signInRes.status()).toBe(302);
      if (scenario.pageKind === "new") await withIssuePage(ctx, "alice");
      const tab = await ctx.newPage();
      await assertProjectViewport(tab, testInfo);
      const reads = watchApiRequests(tab);
      await openIssueOnPage(tab, PRIMARY_ISSUE, scenario.pageKind, scenario.subpath);
      await expectLoadSettled(reads);

      const issueReads = reads.requests
        .filter((r) => r.method === "GET")
        .map((r) => new URL(r.path, "http://dispatch"))
        .filter((url) => url.pathname === `/api/v1/issues/${PRIMARY_ISSUE}`);
      expect(
        issueReads.length,
        `cold ${scenario.pageKind} (${scenario.subpath || "default"}) must send an issue read`
      ).toBeGreaterThan(0);
      const wrongForm = issueReads
        .filter((url) => url.searchParams.get("referenced_by_count") !== scenario.expectedForm)
        .map((url) => `${url.pathname}${url.search}`);
      expect(
        wrongForm,
        `cold ${scenario.pageKind} (${scenario.subpath || "default"}) sent an issue read without ${scenario.expectedForm}`
      ).toEqual([]);
    } finally {
      await ctx.close();
    }
  }
});

// ---------------------------------------------------------------------------
// 4. Today's header shows Referenced by (N) with the stored count at first drawing
// ---------------------------------------------------------------------------

test("today's header shows Referenced by (N) with the stored count at the first drawing @corpus @phone", async ({
  corpus,
  page,
}, testInfo) => {
  await assertProjectViewport(page, testInfo);
  const expectedCount = await corpus.queryQNull(PRIMARY_ISSUE);
  const reads = watchApiRequests(page);
  await openIssueOnPage(page, PRIMARY_ISSUE, "today");
  // Today's header draws Referenced by in its Details, which the reader opens.
  await openIssueDetails(page);

  const control = page.locator('[data-referenced-by-control="pill"]');
  await expect(control).toBeVisible();
  await expect(control).toHaveAccessibleName(`Referenced by (${expectedCount})`);
  await expect(control.locator("[data-referenced-by-count-box]")).toHaveText(String(expectedCount));

  expect(
    issueListReads(reads.requests, PRIMARY_ISSUE),
    "today's first drawing must not read the issue's Referenced by list"
  ).toEqual([]);
});

// ---------------------------------------------------------------------------
// 5. New page's margin shows the issue's count at the first drawing with no list read
// ---------------------------------------------------------------------------

test("the new margin shows the issue's count at the first drawing with no list read @corpus @phone", async ({
  corpus,
  page,
}, testInfo) => {
  await assertProjectViewport(page, testInfo);
  const expectedCount = await corpus.queryQNull(PRIMARY_ISSUE);
  const reads = watchApiRequests(page);
  await openIssueOnPage(page, PRIMARY_ISSUE, "new");
  await openDetails(page);

  const control = page.locator('[data-referenced-by-control="margin"]');
  await expect(control).toBeVisible();
  await expect(control).toHaveAccessibleName(`Referenced by (${expectedCount})`);
  await expect(control.locator("[data-referenced-by-count-box]")).toContainText(
    String(expectedCount)
  );
  await expectLoadSettled(reads);

  expect(
    issueListReads(reads.requests, PRIMARY_ISSUE),
    "new margin must draw the issue count without reading the issue's Referenced by list"
  ).toEqual([]);
});

// ---------------------------------------------------------------------------
// 6. Unfilled issue: today's live count; new margin null then fills in same box
// ---------------------------------------------------------------------------

test.describe("an unfilled issue", () => {
  const heldIssue =
    process.env.DISPATCH_TEST_BACKLINK_HOLD_ISSUES?.split(",")[0]?.trim() || PRIMARY_ISSUE;

  test.use({
    corpusCountState: "unfilled",
    corpusHeldIssue: heldIssue,
  });

  test("an unfilled issue: today's page shows main's live count; the new margin draws Referenced by with no number and draws it when the fill reaches the issue @corpus @phone", async ({
    browser,
    corpus,
    page,
  }, testInfo) => {
    const width = await assertProjectViewport(page, testInfo);

    // Require through psql that the held issue has no part '' row of the head's definition.
    const storedBefore = await readStoredCounts([heldIssue]);
    expect(storedBefore[heldIssue]?.stored, `${heldIssue} must start unfilled`).toBe(false);
    const expectedCount = await corpus.queryQNull(heldIssue);

    // 1. Today's page answers the live count equal to Q(NULL) / main's count.
    await openIssueOnPage(page, heldIssue, "today");
    await openIssueDetails(page);
    const todayControl = page.locator('[data-referenced-by-control="pill"]');
    await expect(todayControl).toBeVisible();
    await expect(todayControl).toHaveAccessibleName(`Referenced by (${expectedCount})`);

    // 2. New page answers null, draws "Referenced by" with no number, box reserved.
    const newCtx = await browser.newContext({
      viewport: { height: width === 390 ? 844 : 900, width },
    });
    try {
      const signInRes = await newCtx.request.get("/auth/_dev/signin?login=alice", {
        maxRedirects: 0,
      });
      expect(signInRes.status()).toBe(302);
      await withIssuePage(newCtx, "alice");
      const newPage = await newCtx.newPage();
      await assertProjectViewport(newPage, testInfo);

      const issueReadPromise = newPage.waitForResponse(
        (res) =>
          res.request().method() === "GET" &&
          new URL(res.url()).pathname === `/api/v1/issues/${heldIssue}` &&
          new URL(res.url()).searchParams.get("referenced_by_count") === "stored"
      );
      await openIssueOnPage(newPage, heldIssue, "new");
      const issueReadResponse = await issueReadPromise;
      const body = (await issueReadResponse.json()) as { referenced_by_count: number | null };
      expect(body.referenced_by_count).toBeNull();

      await openDetails(newPage);
      const marginControl = newPage.locator('[data-referenced-by-control="margin"]');
      await expect(marginControl).toBeVisible();
      await expect(marginControl).toHaveAccessibleName("Referenced by");
      const boxBefore = await countBoxRect(newPage, "margin");

      // 3. Release the hold and time the fill's arrival without reloading the page.
      const releaseAt = performance.now();
      await releaseBacklinkHold();
      await expect(marginControl).toHaveAccessibleName(`Referenced by (${expectedCount})`, {
        timeout: 30_000,
      });
      const fillArrivalMs = performance.now() - releaseAt;
      const boxAfter = await countBoxRect(newPage, "margin");

      console.log(
        JSON.stringify({
          box_after: boxAfter,
          box_before: boxBefore,
          check: "c-page:unfilled",
          expected_count: expectedCount,
          fill_arrival_ms: Math.round(fillArrivalMs),
          issue: heldIssue,
          width,
        })
      );

      expect(Math.abs(boxAfter.width - boxBefore.width)).toBeLessThanOrEqual(1);
      expect(Math.abs(boxAfter.height - boxBefore.height)).toBeLessThanOrEqual(1);
    } finally {
      await newCtx.close();
    }
  });
});

// ---------------------------------------------------------------------------
// 7. Issue count 5 and list 1 stay apart (on issues the case makes)
// ---------------------------------------------------------------------------

test("count 5 and list 1 stay apart @corpus @phone", async ({ page }, testInfo) => {
  await assertProjectViewport(page, testInfo);

  // A dedicated project and issue, so the corpus issues' counts are untouched. A new issue counts
  // its own spec.md (an `attached_to` edge: the base statement's arm over `artifacts`), which
  // its Referenced by list shows; 4 comments on the issue that cite it add 4 to the count, while
  // the new page's list leaves out the issue's own comments (`listedEdges` in ReferencedBy.tsx).
  // So the issue's count is 5 and its list holds 1 row.
  const projectKey = `CNT${Math.floor(100 + Math.random() * 899)}`;
  await createProject({ key: projectKey, name: `Count 5 List 1 ${projectKey}` });
  const target = await createIssue({
    project: projectKey,
    title: "Target issue for count 5 list 1",
  });
  expect(
    await queryQNull(target.key),
    `${target.key} counts its own spec.md before any citation`
  ).toBe(1);

  for (let i = 1; i <= 4; i++) {
    await createComment(target.key, { body: `Self citation ${i} to dispatch://${target.key}.` });
  }

  // Wait for the background worker to store the count of 5.
  await expect
    .poll(async () => (await readStoredCounts([target.key]))[target.key]?.count, {
      timeout: 30_000,
    })
    .toBe(5);
  expect(await queryQNull(target.key)).toBe(5);

  await openIssueOnPage(page, target.key, "new");
  await openDetails(page);

  const control = page.locator('[data-referenced-by-control="margin"]');
  await expect(control).toBeVisible();
  await expect(control).toHaveAccessibleName("Referenced by (5)");

  // Open the Referenced by list and verify its own row count (1) stays apart from the issue count (5).
  await control.click();
  const listCount = page.getByTestId("referenced-by-list-count");
  await expect(listCount).toHaveText("1 reference listed");
  await expect(control).toHaveAccessibleName("Referenced by (5)");
});

// ---------------------------------------------------------------------------
// 8. ThreeFormsOneSession: today's page, new page, and Inbox in one session
// ---------------------------------------------------------------------------

test("ThreeFormsOneSession @corpus @phone", async ({ corpus, page }, testInfo) => {
  await assertProjectViewport(page, testInfo);

  // Seed one unread reply on PRIMARY_ISSUE from bob so the Inbox opens its thread body for alice.
  // The comment is the issue's own, which its count holds, so the count is read once the worker
  // has stored it.
  await createComment(
    PRIMARY_ISSUE,
    { body: `Inbox thread check for ${PRIMARY_ISSUE} (@alice).` },
    { login: "bob" }
  );
  const expectedCount = await corpus.queryQNull(PRIMARY_ISSUE);
  await expect
    .poll(async () => (await readStoredCounts([PRIMARY_ISSUE]))[PRIMARY_ISSUE]?.count, {
      timeout: 30_000,
    })
    .toBe(expectedCount);

  const reads = watchApiRequests(page);

  // 1. Today's issue page sends stored_or_live.
  await openIssueOnPage(page, PRIMARY_ISSUE, "today");
  await expectLoadSettled(reads);
  const todayIssueReads = reads.requests
    .filter((r) => r.method === "GET")
    .map((r) => new URL(r.path, "http://dispatch"))
    .filter((u) => u.pathname === `/api/v1/issues/${PRIMARY_ISSUE}`);
  expect(
    todayIssueReads.some((u) => u.searchParams.get("referenced_by_count") === "stored_or_live")
  ).toBe(true);
  await openIssueDetails(page);
  await expect(page.locator('[data-referenced-by-control="pill"]')).toHaveAccessibleName(
    `Referenced by (${expectedCount})`
  );

  // 2. Switch to the new issue page in the same browser session -> sends stored.
  reads.reset();
  await page.evaluate(() => {
    window.localStorage.setItem("dispatch.issue.page:alice", "outline");
  });
  await page.goto(`/issues/${PRIMARY_ISSUE}`);
  await expect(page.locator("[data-issue-page]")).toBeVisible();
  await expectLoadSettled(reads);
  const newIssueReads = reads.requests
    .filter((r) => r.method === "GET")
    .map((r) => new URL(r.path, "http://dispatch"))
    .filter((u) => u.pathname === `/api/v1/issues/${PRIMARY_ISSUE}`);
  expect(newIssueReads.some((u) => u.searchParams.get("referenced_by_count") === "stored")).toBe(
    true
  );

  // 3. Navigate to the Inbox in the same browser session and open the thread -> sends no option
  //    and draws no ReferencedByCountControl.
  reads.reset();
  await page.goto("/");
  const inboxRow = page.getByText(`Inbox thread check for ${PRIMARY_ISSUE}`).first();
  await expect(inboxRow).toBeVisible();
  await inboxRow.click();
  await expectLoadSettled(reads);

  const inboxIssueReads = reads.requests
    .filter((r) => r.method === "GET")
    .map((r) => new URL(r.path, "http://dispatch"))
    .filter((u) => u.pathname === `/api/v1/issues/${PRIMARY_ISSUE}`);
  expect(
    inboxIssueReads.length,
    "Inbox thread body must read the issue with no option"
  ).toBeGreaterThan(0);
  for (const url of inboxIssueReads) {
    expect(url.searchParams.has("referenced_by_count")).toBe(false);
  }
  await expect(page.locator("[data-referenced-by-control]")).toHaveCount(0);
});

// ---------------------------------------------------------------------------
// 9. Count control keeps its box when the number arrives or changes
// ---------------------------------------------------------------------------

test("the count's control keeps its box when the number arrives or changes @corpus @phone", async ({
  browser,
  corpus,
  page,
}, testInfo) => {
  const width = await assertProjectViewport(page, testInfo);
  const beforeCount = await corpus.queryQNull(PRIMARY_ISSUE);

  // Today's header pill before and after a live increment.
  await openIssueOnPage(page, PRIMARY_ISSUE, "today");
  await openIssueDetails(page);
  const pill = page.locator('[data-referenced-by-control="pill"]');
  await expect(pill).toHaveAccessibleName(`Referenced by (${beforeCount})`);
  const pillBefore = await countBoxRect(page, "pill");

  // New page margin in a second context before and after the same increment.
  const newCtx = await browser.newContext({
    viewport: { height: width === 390 ? 844 : 900, width },
  });
  try {
    const signInRes = await newCtx.request.get("/auth/_dev/signin?login=alice", {
      maxRedirects: 0,
    });
    expect(signInRes.status()).toBe(302);
    await withIssuePage(newCtx, "alice");
    const newPage = await newCtx.newPage();
    await assertProjectViewport(newPage, testInfo);
    await openIssueOnPage(newPage, PRIMARY_ISSUE, "new");
    await openDetails(newPage);
    const margin = newPage.locator('[data-referenced-by-control="margin"]');
    await expect(margin).toHaveAccessibleName(`Referenced by (${beforeCount})`);
    const marginBefore = await countBoxRect(newPage, "margin");

    await createComment(PRIMARY_HOST, {
      body: `Box stability citation to dispatch://${PRIMARY_ISSUE}.`,
    });
    corpus.recordDelta(PRIMARY_ISSUE, { comment_block_links: 1, mentions: 1 });
    const afterCount = await corpus.queryQNull(PRIMARY_ISSUE);
    expect(afterCount).toBe(beforeCount + 1);

    await expect(pill).toHaveAccessibleName(`Referenced by (${afterCount})`, { timeout: 15_000 });
    await expect(margin).toHaveAccessibleName(`Referenced by (${afterCount})`, { timeout: 15_000 });

    const pillAfter = await countBoxRect(page, "pill");
    const marginAfter = await countBoxRect(newPage, "margin");

    expect(Math.abs(pillAfter.width - pillBefore.width)).toBeLessThanOrEqual(1);
    expect(Math.abs(pillAfter.height - pillBefore.height)).toBeLessThanOrEqual(1);
    expect(Math.abs(marginAfter.width - marginBefore.width)).toBeLessThanOrEqual(1);
    expect(Math.abs(marginAfter.height - marginBefore.height)).toBeLessThanOrEqual(1);
  } finally {
    await newCtx.close();
  }
});

// ---------------------------------------------------------------------------
// 10. Layout shift is at most 0.1 at both widths
// ---------------------------------------------------------------------------

test("the load's layout shift is at most 0.1 @corpus @phone", async ({
  browser,
  page,
}, testInfo) => {
  const width = await assertProjectViewport(page, testInfo);

  const measureCls = async (pageKind: IssuePageKind): Promise<number> => {
    const ctx = await browser.newContext({
      viewport: { height: width === 390 ? 844 : 900, width },
    });
    try {
      const signInRes = await ctx.request.get("/auth/_dev/signin?login=alice", { maxRedirects: 0 });
      expect(signInRes.status()).toBe(302);
      if (pageKind === "new") await withIssuePage(ctx, "alice");
      await ctx.addInitScript(() => {
        const w = window as LayoutShiftWindow;
        w.__dispatchCls = 0;
        const observer = new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            const shift = entry as PerformanceEntry & {
              hadRecentInput?: boolean;
              value?: number;
            };
            if (!shift.hadRecentInput && typeof shift.value === "number") {
              w.__dispatchCls = (w.__dispatchCls ?? 0) + shift.value;
            }
          }
        });
        observer.observe({ buffered: true, type: "layout-shift" });
      });
      const tab = await ctx.newPage();
      await assertProjectViewport(tab, testInfo);
      const reads = watchApiRequests(tab);
      await openIssueOnPage(tab, PRIMARY_ISSUE, pageKind);
      await expectLoadSettled(reads);
      const cls = await tab.evaluate(() => (window as LayoutShiftWindow).__dispatchCls ?? 0);
      console.log(
        JSON.stringify({ check: "c-page:cls", cls, issue: PRIMARY_ISSUE, page: pageKind, width })
      );
      return cls;
    } finally {
      await ctx.close();
    }
  };

  expect(await measureCls("today")).toBeLessThanOrEqual(0.1);
  expect(await measureCls("new")).toBeLessThanOrEqual(0.1);
});

// ---------------------------------------------------------------------------
// 11. AwaitedSave/<page>/<act> for every row of e2e/awaited-saves.ts
// ---------------------------------------------------------------------------

/** Executes one timed run of an awaited save act on `page`, returning the gesture-to-drawn-result
 *  elapsed milliseconds and the corpus issue key whose Q(NULL) changed. */
async function runAwaitedSaveOnce(
  page: Page,
  pageKind: IssuePageKind,
  rowId: string,
  runIndex: number,
  corpus: CorpusFixture
): Promise<{ readonly elapsedMs: number; readonly targetIssue: string }> {
  const targetIssue = PRIMARY_ISSUE;
  const hostIssue = PRIMARY_HOST;
  const tag = `${rowId}-${pageKind}-run-${runIndex}`;

  switch (rowId) {
    case "set-or-clear-parent": {
      const child = await createIssue({ project: "SHAPEA", title: `Parent test child ${tag}` });
      await openIssueOnPage(page, child.key, pageKind);
      if (pageKind === "new") {
        await openDetails(page);
        await page
          .getByRole("button", { name: /Set parent|Parent/ })
          .first()
          .click();
      } else {
        await page
          .getByRole("button", { name: /Parent|Set parent/i })
          .first()
          .click();
      }
      const input = page.locator("#issue-parent");
      await input.fill(targetIssue);
      const started = performance.now();
      await input.press("Enter");
      await expect(page.getByRole("link", { name: new RegExp(targetIssue) }).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { children: 1 });
      return { elapsedMs, targetIssue };
    }

    case "save-blocked-by": {
      const waiter = await createIssue({ project: "SHAPEA", title: `Blocked-by waiter ${tag}` });
      await openIssueOnPage(page, waiter.key, "new");
      await openDetails(page);
      await page
        .getByRole("button", { name: /Blocked by/i })
        .first()
        .click();
      const box = page.getByRole("textbox", { name: /Blocked by/i }).first();
      await box.fill(targetIssue);
      const saveBtn = page.getByRole("button", { name: /^Save$/ }).first();
      const started = performance.now();
      await saveBtn.click();
      await expect(page.getByRole("link", { name: new RegExp(targetIssue) }).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { blocked_issues: 1 });
      return { elapsedMs, targetIssue };
    }

    case "status-move-unlinks-children": {
      // Seed a child linked to targetIssue, then move the child or unlink children via status-change.
      const parent = targetIssue;
      const child = await createIssue({
        parent,
        project: "SHAPEA",
        title: `Unlink child ${tag}`,
      });
      corpus.recordDelta(targetIssue, { children: 1 });
      await openIssueOnPage(page, parent, pageKind);
      const statusBtn = page
        .getByRole("combobox", { name: /Status/i })
        .or(page.getByRole("button", { name: /Status/i }));
      await statusBtn.first().click();
      const doneOption = page
        .getByRole("option", { name: /Done/i })
        .or(page.getByRole("menuitemradio", { name: /Done/i }));
      const started = performance.now();
      await doneOption.first().click();
      const unlinkBtn = page.getByRole("button", { name: /Unlink/i });
      await expect(unlinkBtn).toBeVisible();
      await unlinkBtn.click();
      await expect(page.getByText(child.key)).toBeHidden();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { children: -1 });
      return { elapsedMs, targetIssue };
    }

    case "post-citing-item": {
      await openIssueOnPage(page, hostIssue, pageKind, pageKind === "today" ? "/conversation" : "");
      const bodyText = `Awaited save citation ${tag} dispatch://${targetIssue}`;
      const composer = page.getByRole("textbox", { name: /Comment|Message|Reply/i }).first();
      await composer.fill(bodyText);
      const sendBtn = page.getByRole("button", { name: /^Send$/ }).first();
      const started = performance.now();
      await sendBtn.click();
      await expect(page.getByText(bodyText).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { comment_block_links: 1, mentions: 1 });
      return { elapsedMs, targetIssue };
    }

    case "edit-comment-citation": {
      const created = await createComment(hostIssue, {
        body: `Editable baseline comment ${tag}.`,
      });
      await openIssueOnPage(page, hostIssue, pageKind, pageKind === "today" ? "/conversation" : "");
      await expect(page.getByText(`Editable baseline comment ${tag}.`).first()).toBeVisible();
      const editBtn = page.getByRole("button", { name: /^Edit$/ }).first();
      await editBtn.click();
      const editedText = `Edited comment ${tag} now cites dispatch://${targetIssue}`;
      const editBox = page.getByRole("textbox", { name: /Edit|Comment/i }).first();
      await editBox.fill(editedText);
      const saveBtn = page.getByRole("button", { name: /^Save$/ }).first();
      const started = performance.now();
      await saveBtn.click();
      await expect(page.getByText(editedText).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      expect(created.id).toBeTruthy();
      corpus.recordDelta(targetIssue, { comment_block_links: 1, mentions: 1 });
      return { elapsedMs, targetIssue };
    }

    case "new-message-thread": {
      await openIssueOnPage(page, hostIssue, "new", "/threads");
      const msgText = `New thread message ${tag} cites dispatch://${targetIssue}`;
      const box = page.getByRole("textbox", { name: /Message|New message/i }).first();
      await box.fill(msgText);
      const sendBtn = page.getByRole("button", { name: /^Send$/ }).first();
      const started = performance.now();
      await sendBtn.click();
      await expect(page.getByText(msgText).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { mentions: 1, message_block_links: 1 });
      return { elapsedMs, targetIssue };
    }

    case "answer-decline-clarify-ask": {
      await openIssueOnPage(page, hostIssue, pageKind, pageKind === "today" ? "/conversation" : "");
      const answerText = `Ask answer ${tag} citing dispatch://${targetIssue}`;
      const answerBox = page.getByRole("textbox", { name: /Answer/i }).first();
      await answerBox.fill(answerText);
      const submitBtn = page.getByRole("button", { name: /^Answer$/ }).first();
      const started = performance.now();
      await submitBtn.click();
      await expect(page.getByText(answerText).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { ask_block_links: 1, mentions: 1 });
      return { elapsedMs, targetIssue };
    }

    case "paste-or-drop-file": {
      await openIssueOnPage(
        page,
        targetIssue,
        pageKind,
        pageKind === "today" ? "/conversation" : ""
      );
      const fileName = `draft-${tag}.txt`;
      const fileInput = page.locator('input[type="file"]').first();
      const started = performance.now();
      await fileInput.setInputFiles({
        buffer: Buffer.from(`File attached for ${tag}`),
        mimeType: "text/plain",
        name: fileName,
      });
      await expect(page.getByText(fileName).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { issue_artifacts: 1, issue_versions: 1 });
      return { elapsedMs, targetIssue };
    }

    case "new-document-or-upload": {
      await openIssueOnPage(page, targetIssue, "today", "/artifacts");
      await page.getByRole("button", { name: "New document" }).click();
      const docTitle = `Doc ${tag}`;
      await page.getByRole("textbox", { name: "Title" }).fill(docTitle);
      const createBtn = page.getByRole("button", { name: "Create" });
      const started = performance.now();
      await createBtn.click();
      await expect(page.getByText(docTitle).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { issue_artifacts: 1, issue_versions: 1 });
      return { elapsedMs, targetIssue };
    }

    case "remove-document-or-file": {
      const created = await createIssueArtifact(targetIssue, {
        name: `removable-${tag}.md`,
      });
      corpus.recordDelta(targetIssue, { issue_artifacts: 1, issue_versions: 1 });
      await openIssueOnPage(page, targetIssue, "today", `/artifacts/${created.artifact.slug}`);
      const removeBtn = page.getByRole("button", { name: /Remove/i }).first();
      const started = performance.now();
      await removeBtn.click();
      await expect(removeBtn).toBeHidden();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { issue_artifacts: -1, issue_versions: -1 });
      return { elapsedMs, targetIssue };
    }

    case "new-version-or-rebuild": {
      const doc = await createIssueArtifact(targetIssue, {
        content: `# Version test ${tag}\n\nCites dispatch://${targetIssue}.\n`,
        name: `versioned-${tag}.md`,
      });
      corpus.recordDelta(targetIssue, { issue_artifacts: 1, issue_versions: 1 });
      await openIssueOnPage(page, targetIssue, "today", `/artifacts/${doc.artifact.slug}`);
      await page.getByRole("button", { name: /New version/i }).click();
      const summary = `Named version ${tag}`;
      await page.getByRole("textbox", { name: /Summary/i }).fill(summary);
      const submitBtn = page.getByRole("button", { name: /Save version|Create/i }).first();
      const started = performance.now();
      await submitBtn.click();
      await expect(page.getByText(summary).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { issue_versions: 1 });
      return { elapsedMs, targetIssue };
    }

    case "accept-suggestion": {
      const doc = await createIssueArtifact(hostIssue, {
        content: `# Suggestion host ${tag}\n\nReplace this line.\n`,
        name: `suggest-accept-${tag}.md`,
      });
      const suggestion = await createComment(hostIssue, {
        anchor: { artifact: doc.artifact.slug, quote: "Replace this line." },
        body: `Suggest citing dispatch://${targetIssue}`,
        suggestion: { replace_with: `Now cites dispatch://${targetIssue}.` },
      });
      await openIssueOnPage(
        page,
        hostIssue,
        pageKind,
        pageKind === "today" ? `/artifacts/${doc.artifact.slug}` : ""
      );
      const acceptBtn = page.getByRole("button", { name: /^Accept$/ }).first();
      const started = performance.now();
      await acceptBtn.click();
      await expect(page.getByText(`Now cites dispatch://${targetIssue}.`).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      expect(suggestion.id).toBeTruthy();
      return { elapsedMs, targetIssue };
    }

    case "reject-suggestion": {
      const doc = await createIssueArtifact(hostIssue, {
        content: `# Suggestion reject ${tag}\n\nKeep this line.\n`,
        name: `suggest-reject-${tag}.md`,
      });
      const suggestion = await createComment(hostIssue, {
        anchor: { artifact: doc.artifact.slug, quote: "Keep this line." },
        body: `Rejectable suggestion citing dispatch://${targetIssue}`,
        suggestion: { replace_with: `Inserted citation dispatch://${targetIssue}.` },
      });
      await openIssueOnPage(page, hostIssue, pageKind, pageKind === "today" ? "/conversation" : "");
      const rejectBtn = page.getByRole("button", { name: /^Reject$/ }).first();
      const started = performance.now();
      await rejectBtn.click();
      await expect(page.getByText(/Rejected/i).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      expect(suggestion.id).toBeTruthy();
      return { elapsedMs, targetIssue };
    }

    case "change-decision-by-comment": {
      await openIssueOnPage(
        page,
        hostIssue,
        pageKind,
        pageKind === "today" ? "/conversation" : "/decisions"
      );
      const changeBtn = page.getByRole("button", { name: /Change/i }).first();
      await changeBtn.click();
      const commentText = `Decision change ${tag} citing dispatch://${targetIssue}`;
      const box = page.getByRole("textbox").first();
      await box.fill(commentText);
      const sendBtn = page.getByRole("button", { name: /Send|Submit/i }).first();
      const started = performance.now();
      await sendBtn.click();
      await expect(page.getByText(commentText).first()).toBeVisible();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { comment_block_links: 1, mentions: 1 });
      return { elapsedMs, targetIssue };
    }

    case "request-changes-approval": {
      const doc = await createIssueArtifact(hostIssue, {
        content: `# Approval doc ${tag}\n\nReady for review.\n`,
        name: `approval-${tag}.md`,
      });
      await requestApproval(doc.artifact.id, {});
      await openIssueOnPage(
        page,
        hostIssue,
        pageKind,
        pageKind === "today" ? `/artifacts/${doc.artifact.slug}` : ""
      );
      await page.getByRole("button", { name: "Request changes" }).first().click();
      const dialog = page.getByRole("dialog", { name: "Request changes" });
      await expect(dialog).toBeVisible();
      const reason = `Needs update citing dispatch://${targetIssue} (${tag})`;
      await dialog.getByRole("textbox", { name: "Reason" }).fill(reason);
      const submitBtn = dialog.getByRole("button", { name: "Request changes" });
      const started = performance.now();
      await submitBtn.click();
      await expect(dialog).toBeHidden();
      const elapsedMs = performance.now() - started;
      corpus.recordDelta(targetIssue, { ask_block_links: 1, mentions: 1 });
      return { elapsedMs, targetIssue };
    }

    default:
      throw new Error(`Unhandled awaited-save row id: ${rowId}`);
  }
}

for (const { page: pageKind, row } of awaitedSaveCases(AWAITED_SAVE_ROWS)) {
  test(`AwaitedSave/${pageKind}/${row.act} @corpus @phone`, async ({ corpus, page }, testInfo) => {
    const width = await assertProjectViewport(page, testInfo);
    const times: number[] = [];

    for (let run = 1; run <= AWAITED_SAVE_RUNS; run++) {
      if (run > 1) {
        await corpus.verify();
      }
      const beforeQ = await corpus.queryQNull(PRIMARY_ISSUE);
      const { elapsedMs, targetIssue } = await runAwaitedSaveOnce(
        page,
        pageKind,
        row.id,
        run,
        corpus
      );
      const afterQ = await corpus.queryQNull(targetIssue);
      expect(
        afterQ,
        `AwaitedSave/${pageKind}/${row.act} run ${run} must change Q(NULL) of ${targetIssue}`
      ).not.toBe(beforeQ);

      times.push(elapsedMs);
      console.log(
        JSON.stringify({
          act: row.act,
          after_q: afterQ,
          before_q: beforeQ,
          check: "c-page:awaited-save",
          elapsed_ms: Math.round(elapsedMs * 100) / 100,
          page: pageKind,
          run,
          width,
        })
      );
      expect(
        elapsedMs,
        `AwaitedSave/${pageKind}/${row.act} run ${run} (${width}px) took ${elapsedMs.toFixed(1)} ms, want <= 200 ms`
      ).toBeLessThanOrEqual(200);
    }

    expect(times).toHaveLength(AWAITED_SAVE_RUNS);
  });
}
