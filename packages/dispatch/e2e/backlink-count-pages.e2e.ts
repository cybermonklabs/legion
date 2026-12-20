/**
 * Browser checks for `c-page` (plan section 11): both issue pages (today's and the new page) and
 * the Inbox over the production-sized corpus (`SHAPEA`..`SHAPEJ`, each with large issue
 * `SHAPEx-1`).
 *
 * Every row is tagged `@corpus @phone` so both `chromium` (1440 px) and `iphone` (390 px) run it,
 * skips unless `DISPATCH_E2E_CORPUS=1`, imports `test` from `./corpus-test` (no database reset),
 * and asserts its viewport width first. Each group's title is distinct so `--grep '<group title>'`
 * selects exactly one group.
 *
 * @stack real the issue read's stored count and its count source, the live socket's backlink_count
 * frames and the server's timing over the production-sized corpus, which no recording holds
 */

import type { Response } from "@playwright/test";

import { createComment, createIssue, createProject } from "./api";
import type { IssuePageKind } from "./awaited-saves";
import {
  type AccessLine,
  assertProjectViewport,
  awaitAccessLines,
  countBoxRect,
  issueListReads,
  type LayoutShiftWindow,
  ON_MAIN_SERVER,
  openIssueOnPage,
  PRIMARY_HOST,
  PRIMARY_ISSUE,
  releaseBacklinkHold,
  serverLogOffset,
  watchFirstShownCount,
} from "./backlink-count-pages-helpers";
import {
  CORPUS_ISSUES,
  expect,
  type Page,
  queryQNull,
  readStoredCounts,
  test,
} from "./corpus-test";
import { inboxPane } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { openIssueDetails } from "./issue-details";
import { openDetails } from "./issue-page";
import { SELECTORS as NODE_SELECTORS } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { expectLoadSettled, watchApiRequests } from "./traffic";

// ---------------------------------------------------------------------------
// 1. Timing case (holds the head's issue read; records main's beside it)
// ---------------------------------------------------------------------------

// SLOW(>=2s): a fresh context per large issue and page, twenty loads of the corpus's large issues.
test.describe("the issue read is within 200 ms at the server", () => {
  test.use({
    corpusCountState: process.env.DISPATCH_E2E_CORPUS_MAIN === "1" ? "any" : "stored",
  });

  test("the issue read is within 200 ms at the server @corpus @phone", async ({
    browser,
    page,
  }, testInfo) => {
    // Twenty loads of the corpus's large issues, each in a context of its own.
    test.setTimeout(300_000);
    const width = await assertProjectViewport(page, testInfo);
    const onMain = process.env.DISPATCH_E2E_CORPUS_MAIN === "1";
    for (const issue of CORPUS_ISSUES) {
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
          const path = `/api/v1/issues/${issue}`;
          const isIssueRead = (res: Response) =>
            res.request().method() === "GET" && new URL(res.url()).pathname === path;
          // Each read of the issue the page has had answered by the time the log is read has a
          // line the read waits for, so the slowest of them is not missed for a line not yet
          // written.
          let answered = 0;
          tab.on("response", (res) => {
            if (isIssueRead(res)) answered += 1;
          });
          const offset = serverLogOffset();
          const responsePromise = tab.waitForResponse(isIssueRead);
          await tab.goto(`/issues/${issue}`);
          const response = await responsePromise;
          expect(response.status()).toBe(200);
          const { lines } = await awaitAccessLines(
            offset,
            Array.from({ length: Math.max(1, answered) }, () => ({ method: "GET", path }))
          );
          // The page may send more than one read of the issue; the check holds the slowest.
          const slowest = lines
            .filter((line) => line.method === "GET" && line.path === path)
            .reduce<AccessLine | undefined>(
              (most, line) => (most === undefined || line.elapsedMs > most.elapsedMs ? line : most),
              undefined
            );
          if (slowest === undefined) {
            throw new Error(`the server's log holds no line of GET ${path}`);
          }
          const elapsedMs = slowest.elapsedMs;
          console.log(
            JSON.stringify({
              check: "c-page:timing",
              count_source: slowest.countSource,
              elapsed_ms: elapsedMs,
              issue,
              page: pageKind,
              server: onMain ? "main" : "head",
              source: "access_log",
              width,
            })
          );
          // main's read is recorded beside the head's and held to nothing.
          if (!onMain) {
            expect
              .soft(
                elapsedMs,
                `${pageKind} page issue read on ${issue} (${width}px) took ${elapsedMs} ms at the server, want <= 200 ms`
              )
              .toBeLessThanOrEqual(200);
          }
        } finally {
          await ctx.close();
        }
      }
    }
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
  const pill = '[data-referenced-by-control="pill"]';
  // The pill's name in the first frame that shows it, recorded from the page's load on, before
  // Details opens it.
  const firstShown = await watchFirstShownCount(page, pill);
  await openIssueOnPage(page, PRIMARY_ISSUE, "today");
  // Today's header draws Referenced by in its Details, which the reader opens.
  await openIssueDetails(page);

  const control = page.locator(pill);
  await expect(control).toBeVisible();
  expect(
    await firstShown(),
    "today's header first drew Referenced by with another count than the stored one"
  ).toBe(`Referenced by (${expectedCount})`);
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
  const margin = '[data-referenced-by-control="margin"]';
  // The margin row's name in the first frame that shows it, recorded from the page's load on,
  // before Details opens it.
  const firstShown = await watchFirstShownCount(page, margin);
  await openIssueOnPage(page, PRIMARY_ISSUE, "new");
  await openDetails(page);

  const control = page.locator(margin);
  await expect(control).toBeVisible();
  expect(
    await firstShown(),
    "the new margin first drew Referenced by with another count than the stored one"
  ).toBe(`Referenced by (${expectedCount})`);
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

  // Seed a thread on PRIMARY_ISSUE that bob started, alice replied in and bob answered: one of
  // alice's own threads, which the Inbox lists and opens in its thread body (`ThreadBody.tsx`'s
  // CommentThreadBody), as `inbox-quoted-range.e2e.ts` seeds one. The comments are the issue's
  // own, which its count holds, so the count is read once the worker has stored it.
  const thread = await createComment(
    PRIMARY_ISSUE,
    // Words with no issue key in them: a key in a body is drawn as its issue's name.
    { body: "Inbox thread check of the three forms." },
    { login: "bob" }
  );
  await createComment(PRIMARY_ISSUE, { body: "Which count do you mean?", reply_to: thread.id });
  await createComment(
    PRIMARY_ISSUE,
    { body: "The one the header draws.", reply_to: thread.id },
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
  await expect(page.locator(NODE_SELECTORS.issuePage)).toBeVisible();
  await expectLoadSettled(reads);
  const newIssueReads = reads.requests
    .filter((r) => r.method === "GET")
    .map((r) => new URL(r.path, "http://dispatch"))
    .filter((u) => u.pathname === `/api/v1/issues/${PRIMARY_ISSUE}`);
  expect(newIssueReads.some((u) => u.searchParams.get("referenced_by_count") === "stored")).toBe(
    true
  );

  // 3. Open the thread in the Inbox in the same browser session, by the address its row has
  //    (`?item=`, as `inbox-quoted-range.e2e.ts` opens one) -> sends no option and draws no
  //    ReferencedByCountControl.
  reads.reset();
  await page.goto(`/?item=${encodeURIComponent(replyRowId(thread.id))}`);
  // The pane draws the thread's first words twice at 390 px: in its heading and in the comment.
  await expect(
    inboxPane(page).getByText("Inbox thread check of the three forms.").first()
  ).toBeVisible();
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
        const w = window as LayoutShiftWindow & { __dispatchClsEntries?: unknown[] };
        w.__dispatchCls = 0;
        w.__dispatchClsEntries = [];
        const describe = (node: Node | null | undefined): string => {
          if (!node) return "null";
          const text = (node.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 80);
          if (!(node instanceof Element)) return `${node.nodeName} "${text}"`;
          const classes = [...node.classList].slice(0, 3).join(".");
          const label = node.getAttribute("aria-label") ?? node.getAttribute("data-testid") ?? "";
          return `${node.tagName.toLowerCase()}${node.id ? `#${node.id}` : ""}${classes ? `.${classes}` : ""}${label ? `[${label}]` : ""} "${text}"`;
        };
        const rect = (r: DOMRectReadOnly | undefined) =>
          r ? [Math.round(r.x), Math.round(r.y), Math.round(r.width), Math.round(r.height)] : null;
        const observer = new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            const shift = entry as PerformanceEntry & {
              hadRecentInput?: boolean;
              value?: number;
              sources?: readonly {
                node?: Node | null;
                previousRect?: DOMRectReadOnly;
                currentRect?: DOMRectReadOnly;
              }[];
            };
            if (!shift.hadRecentInput && typeof shift.value === "number") {
              w.__dispatchCls = (w.__dispatchCls ?? 0) + shift.value;
              w.__dispatchClsEntries?.push({
                at: Math.round(shift.startTime),
                sources: (shift.sources ?? []).map((source) => ({
                  current: rect(source.currentRect),
                  node: describe(source.node),
                  previous: rect(source.previousRect),
                })),
                value: Number(shift.value.toFixed(5)),
              });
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
      const entries = await tab.evaluate(
        () => (window as Window & { __dispatchClsEntries?: unknown[] }).__dispatchClsEntries ?? []
      );
      console.log(
        JSON.stringify({ check: "c-page:cls", cls, issue: PRIMARY_ISSUE, page: pageKind, width })
      );
      console.log(
        JSON.stringify({ check: "c-page:cls-entries", entries, page: pageKind, width })
      );
      return cls;
    } finally {
      await ctx.close();
    }
  };

  expect(await measureCls("today")).toBeLessThanOrEqual(0.1);
  expect(await measureCls("new")).toBeLessThanOrEqual(0.1);
});

test.describe("diag today page shift on any server", () => {
  test.use({ corpusCountState: "any" });

  test("diag today page shift on any server @corpus @phone", async ({ browser, page }, testInfo) => {
    const width = await assertProjectViewport(page, testInfo);
    const ctx = await browser.newContext({
      viewport: { height: width === 390 ? 844 : 900, width },
    });
    try {
      const signInRes = await ctx.request.get("/auth/_dev/signin?login=alice", { maxRedirects: 0 });
      expect(signInRes.status()).toBe(302);
      await ctx.addInitScript(() => {
        const w = window as LayoutShiftWindow & { __dispatchClsEntries?: unknown[] };
        w.__dispatchCls = 0;
        w.__dispatchClsEntries = [];
        const describe = (node: Node | null | undefined): string => {
          if (!node) return "null";
          const text = (node.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 80);
          if (!(node instanceof Element)) return `${node.nodeName} "${text}"`;
          const classes = [...node.classList].slice(0, 3).join(".");
          const label = node.getAttribute("aria-label") ?? node.getAttribute("data-testid") ?? "";
          return `${node.tagName.toLowerCase()}${node.id ? `#${node.id}` : ""}${classes ? `.${classes}` : ""}${label ? `[${label}]` : ""} "${text}"`;
        };
        const rect = (r: DOMRectReadOnly | undefined) =>
          r ? [Math.round(r.x), Math.round(r.y), Math.round(r.width), Math.round(r.height)] : null;
        const observer = new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            const shift = entry as PerformanceEntry & {
              hadRecentInput?: boolean;
              value?: number;
              sources?: readonly {
                node?: Node | null;
                previousRect?: DOMRectReadOnly;
                currentRect?: DOMRectReadOnly;
              }[];
            };
            if (!shift.hadRecentInput && typeof shift.value === "number") {
              w.__dispatchCls = (w.__dispatchCls ?? 0) + shift.value;
              w.__dispatchClsEntries?.push({
                at: Math.round(shift.startTime),
                sources: (shift.sources ?? []).map((source) => ({
                  current: rect(source.currentRect),
                  node: describe(source.node),
                  previous: rect(source.previousRect),
                })),
                value: Number(shift.value.toFixed(5)),
              });
            }
          }
        });
        observer.observe({ buffered: true, type: "layout-shift" });
      });
      const tab = await ctx.newPage();
      await assertProjectViewport(tab, testInfo);
      const reads = watchApiRequests(tab);
      await openIssueOnPage(tab, PRIMARY_ISSUE, "today");
      await expectLoadSettled(reads);
      const cls = await tab.evaluate(() => (window as LayoutShiftWindow).__dispatchCls ?? 0);
      const entries = await tab.evaluate(
        () => (window as Window & { __dispatchClsEntries?: unknown[] }).__dispatchClsEntries ?? []
      );
      const server = process.env.DISPATCH_E2E_CORPUS_MAIN === "1" ? "main" : "head";
      console.log(
        JSON.stringify({ check: "c-page:cls", cls, issue: PRIMARY_ISSUE, page: "today", server, width })
      );
      console.log(
        JSON.stringify({ check: "c-page:cls-entries", entries, page: "today", server, width })
      );
    } finally {
      await ctx.close();
    }
  });
});

// ---------------------------------------------------------------------------
// 11. Against main's server, each page reads the issue once more after the refusal
// ---------------------------------------------------------------------------

/** One read of the issue that a page sent, in the order it sent them: the count form it carried,
 *  or null for none, its status, and the `code` or `referenced_by_count` of its answer. */
interface IssueRead {
  readonly code: unknown;
  readonly count: unknown;
  readonly form: string | null;
  readonly status: number;
}

test.describe("against a server of the base", () => {
  test.skip(
    !ON_MAIN_SERVER,
    "this case runs against main's server serving this tree's web (DISPATCH_E2E_CORPUS_MAIN_SERVER=1)"
  );
  test.use({ corpusCountState: "any" });

  // SLOW(>=2s): a cold load of each page of the corpus's large issue, each in a context of its own.
  test("against a server of the base, each page reads the issue once more and draws what that read answers @corpus @phone", async ({
    browser,
    page,
  }, testInfo) => {
    const width = await assertProjectViewport(page, testInfo);
    const path = `/api/v1/issues/${PRIMARY_ISSUE}`;

    // main's server refuses each page's stored form, `ownForm`. A cold load of the page then reads
    // the issue once more, in `fallback`, and no more: one read in its own form answered 400, then
    // one answered 200, whose count `expectDrawn` holds the drawing to.
    const expectOneMoreRead = async (
      pageKind: IssuePageKind,
      ownForm: string,
      fallback: string | null,
      expectDrawn: (tab: Page, answered: unknown) => Promise<void>
    ) => {
      const ctx = await browser.newContext({
        viewport: { height: width === 390 ? 844 : 900, width },
      });
      try {
        const signInRes = await ctx.request.get("/auth/_dev/signin?login=alice", {
          maxRedirects: 0,
        });
        expect(signInRes.status()).toBe(302);
        if (pageKind === "new") await withIssuePage(ctx, "alice");
        const tab = await ctx.newPage();
        await assertProjectViewport(tab, testInfo);
        const sent: Promise<IssueRead>[] = [];
        tab.on("request", (request) => {
          const url = new URL(request.url());
          if (request.method() !== "GET" || url.pathname !== path) return;
          const form = url.searchParams.get("referenced_by_count");
          sent.push(
            request.response().then(async (response) => {
              if (response === null) return { code: null, count: undefined, form, status: 0 };
              const body = (await response.json()) as {
                code?: unknown;
                referenced_by_count?: unknown;
              };
              return {
                code: body.code,
                count: body.referenced_by_count,
                form,
                status: response.status(),
              };
            })
          );
        });
        const reads = watchApiRequests(tab);
        await openIssueOnPage(tab, PRIMARY_ISSUE, pageKind);
        await expectLoadSettled(reads);
        const answered = await Promise.all(sent);
        expect(
          answered.map((read) => ({
            code: read.status === 200 ? undefined : read.code,
            form: read.form,
            status: read.status,
          })),
          `${pageKind} page's reads of ${PRIMARY_ISSUE} against main's server`
        ).toEqual([
          { code: "INVALID_QUERY", form: ownForm, status: 400 },
          { code: undefined, form: fallback, status: 200 },
        ]);
        await expectDrawn(tab, answered[1]?.count);
      } finally {
        await ctx.close();
      }
    };

    await expectOneMoreRead("today", "stored_or_live", null, async (tab, count) => {
      expect(typeof count, "main's read with no form answers a count").toBe("number");
      await openIssueDetails(tab);
      await expect(tab.locator('[data-referenced-by-control="pill"]')).toHaveAccessibleName(
        `Referenced by (${count})`
      );
    });
    await expectOneMoreRead("new", "stored", "none", async (tab, count) => {
      expect(count, "main's read with none answers no count").toBeNull();
      await openDetails(tab);
      await expect(tab.locator('[data-referenced-by-control="margin"]')).toHaveAccessibleName(
        "Referenced by"
      );
    });
  });
});
