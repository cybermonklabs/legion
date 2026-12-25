/**
 * Browser checks for `c-page` (plan section 11): both issue pages (today's and the new page) and
 * the Inbox over the production-sized corpus (`SHAPEA`..`SHAPEJ`, each with large issue
 * `SHAPEx-1`).
 *
 * No CI target holds this file: it runs by hand (`e2e/README.md`, "The backlink count's corpus
 * specs"). Every row is tagged `@corpus @phone` so both `chromium` (1440 px) and `iphone` (390 px)
 * run it, skips unless `DISPATCH_E2E_CORPUS=1`, imports `test` from `./corpus-test` (no database
 * reset), and asserts its viewport width first. Each group's title is distinct so
 * `--grep '<group title>'` selects exactly one group.
 *
 * @stack real the issue read's stored count and its count source, the live socket's backlink_count
 * frames and the server's timing over the production-sized corpus, which no recording holds
 */

import type { Response } from "@playwright/test";

import { createComment, createIssue, createProject, deleteComment } from "./api";
import type { IssuePageKind } from "./awaited-saves";
import {
  type AccessLine,
  assertProjectViewport,
  awaitAccessLines,
  COUNT_CONTROL,
  type CountRects,
  type CountState,
  countBoxRect,
  countRects,
  expectRectsHeld,
  holdBacklinkIssues,
  issueListReads,
  type LayoutShiftWindow,
  ON_MAIN_SERVER,
  openIssueOnPage,
  PRIMARY_HOST,
  PRIMARY_ISSUE,
  releaseBacklinkHold,
  reserveDocumentForAuthor,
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
import { holdRequests } from "./held-press";
import { inboxPane } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { openIssueDetails } from "./issue-details";
import { openDetails } from "./issue-page";
import { SELECTORS as NODE_SELECTORS } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { navigateInApp } from "./sends";
import { expectNothingLater, expectQueriesSettled, watchApiRequests, watchLoad } from "./traffic";

test.describe("the issue read is within 200 ms at the server", () => {
  test.use({
    corpusCountState: process.env.DISPATCH_E2E_CORPUS_MAIN === "1" ? "any" : "stored",
  });

  test("the issue read is within 200 ms at the server @corpus @phone", async ({
    browser,
    page,
  }, testInfo) => {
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
      const reads = await watchLoad(tab);
      await expectNothingLater(tab, reads, () => openIssueOnPage(tab, PRIMARY_ISSUE, pageKind));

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
      const reads = await watchLoad(tab);
      await expectNothingLater(tab, reads, () =>
        openIssueOnPage(tab, PRIMARY_ISSUE, scenario.pageKind, scenario.subpath)
      );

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

test("today's header shows Referenced by (N) with the stored count at the first drawing @corpus @phone", async ({
  corpus,
  page,
}, testInfo) => {
  await assertProjectViewport(page, testInfo);
  const expectedCount = await corpus.queryQNull(PRIMARY_ISSUE);
  const reads = watchApiRequests(page);
  const pill = '[data-referenced-by-control="pill"]';
  const firstShown = await watchFirstShownCount(page, pill);
  await openIssueOnPage(page, PRIMARY_ISSUE, "today");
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

test("the new margin shows the issue's count at the first drawing with no list read @corpus @phone", async ({
  corpus,
  page,
}, testInfo) => {
  await assertProjectViewport(page, testInfo);
  const expectedCount = await corpus.queryQNull(PRIMARY_ISSUE);
  const reads = await watchLoad(page);
  const margin = '[data-referenced-by-control="margin"]';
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
  await expectNothingLater(page, reads, () => expect(control).toBeVisible());

  expect(
    issueListReads(reads.requests, PRIMARY_ISSUE),
    "new margin must draw the issue count without reading the issue's Referenced by list"
  ).toEqual([]);
});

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

    const storedBefore = await readStoredCounts([heldIssue]);
    expect(storedBefore[heldIssue]?.stored, `${heldIssue} must start unfilled`).toBe(false);
    const expectedCount = await corpus.queryQNull(heldIssue);

    await openIssueOnPage(page, heldIssue, "today");
    await openIssueDetails(page);
    const todayControl = page.locator('[data-referenced-by-control="pill"]');
    await expect(todayControl).toBeVisible();
    await expect(todayControl).toHaveAccessibleName(`Referenced by (${expectedCount})`);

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

// SLOW(>=2s): an issue and four citations written, the stored count awaited, and both pages loaded.
test("count 5 and list 1 stay apart @corpus @phone", async ({ browser, page }, testInfo) => {
  const width = await assertProjectViewport(page, testInfo);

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

  const citations: string[] = [];
  for (let i = 1; i <= 4; i++) {
    const citation = await createComment(target.key, {
      body: `Self citation ${i} to dispatch://${target.key}.`,
    });
    citations.push(citation.id);
  }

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

  await control.click();
  const listCount = page.getByTestId("referenced-by-list-count");
  await expect(listCount).toHaveText("1 reference listed");
  await expect(control).toHaveAccessibleName("Referenced by (5)");

  const todayCtx = await browser.newContext({
    viewport: { height: width === 390 ? 844 : 900, width },
  });
  try {
    const signInRes = await todayCtx.request.get("/auth/_dev/signin?login=alice", {
      maxRedirects: 0,
    });
    expect(signInRes.status()).toBe(302);
    const todayPage = await todayCtx.newPage();
    await assertProjectViewport(todayPage, testInfo);
    const todayControl = todayPage.locator('[data-referenced-by-control="pill"]');

    try {
      await holdBacklinkIssues([target.key]);
      for (const id of citations) await deleteComment(id);
      expect(
        await queryQNull(target.key),
        `${target.key} must have one live reference once its four citations are deleted`
      ).toBe(1);
      expect(
        (await readStoredCounts([target.key]))[target.key]?.count,
        `the worker counted ${target.key} again through its hold`
      ).toBe(5);

      await openIssueOnPage(todayPage, target.key, "today");
      await openIssueDetails(todayPage);
      await expect(todayControl).toHaveAccessibleName("Referenced by (5)");

      await todayControl.click();
      const todayList = todayPage
        .getByTestId("issue-header")
        .getByRole("region", { exact: true, name: "Referenced by" });
      const todayRows = todayList.locator(":scope > ul > li > ul > li");
      await expect(todayRows).toHaveCount(1);
      await expect(todayRows).toContainText("spec.md");
      await expect(todayList).toContainText(`Attached document · ${target.key}`);
      await expect(todayControl).toHaveAccessibleName("Referenced by (5)");
    } finally {
      await releaseBacklinkHold([target.key]);
    }

    await expect(
      todayControl,
      "today's open page must take the new count with no reload"
    ).toHaveAccessibleName("Referenced by (1)", { timeout: 30_000 });
  } finally {
    await todayCtx.close();
  }
});

// SLOW(>=2s): three stored counts and three surfaces, followed by cached returns with reads held.
test("ThreeFormsOneSession @corpus @phone", async ({ corpus, page }, testInfo) => {
  await assertProjectViewport(page, testInfo);

  const thread = await createComment(
    PRIMARY_ISSUE,
    { body: "Inbox thread check of the three forms." },
    { login: "bob" }
  );
  await createComment(PRIMARY_ISSUE, { body: "Which count do you mean?", reply_to: thread.id });
  await createComment(
    PRIMARY_ISSUE,
    { body: "The one the header draws.", reply_to: thread.id },
    { login: "bob" }
  );
  const todayCount = await corpus.queryQNull(PRIMARY_ISSUE);
  const awaitStoredCount = async (count: number) => {
    await expect
      .poll(async () => (await readStoredCounts([PRIMARY_ISSUE]))[PRIMARY_ISSUE]?.count, {
        timeout: 30_000,
      })
      .toBe(count);
  };
  await awaitStoredCount(todayCount);

  const reads = await watchLoad(page);
  const issuePath = `/api/v1/issues/${PRIMARY_ISSUE}`;
  const answers: Response[] = [];
  page.on("response", (response) => {
    if (response.request().method() === "GET" && new URL(response.url()).pathname === issuePath) {
      answers.push(response);
    }
  });
  await expectNothingLater(page, reads, async () => {
    await page.goto(`/projects/${PRIMARY_ISSUE.split("-")[0]}`);
    await expect(page.locator(`a[data-issue-link][href="/issues/${PRIMARY_ISSUE}"]`)).toBeVisible();
  });
  expect(answers).toHaveLength(0);
  const startup = await page.evaluateHandle(() => window.__dispatchQueryActivity);
  expect(await startup.evaluate((activity) => typeof activity)).toBe("function");

  const sameApp = async () => {
    expect(
      await page.evaluate((activity) => window.__dispatchQueryActivity === activity, startup),
      "all three forms must use the same running app and query client"
    ).toBe(true);
  };
  const readSurface = async (
    form: "stored" | "stored_or_live" | null,
    count: number,
    open: () => Promise<void>
  ) => {
    reads.reset();
    answers.length = 0;
    await expectNothingLater(page, reads, open);
    const requests = reads.requests
      .filter((request) => request.method === "GET")
      .map((request) => new URL(request.path, "http://dispatch"))
      .filter((url) => url.pathname === issuePath);
    expect(
      requests.length,
      `the ${form ?? "Inbox"} surface must read its own issue`
    ).toBeGreaterThan(0);
    for (const url of requests) {
      expect(url.searchParams.getAll("referenced_by_count")).toEqual(form === null ? [] : [form]);
    }
    expect(answers).toHaveLength(requests.length);
    for (const response of answers) {
      expect(response.status()).toBe(200);
      expect(await response.json()).toMatchObject({
        key: PRIMARY_ISSUE,
        referenced_by_count: count,
      });
    }
    expect(issueListReads(reads.requests, PRIMARY_ISSUE)).toEqual([]);
    await sameApp();
  };
  const choice = page
    .getByRole("region", { name: "Preview" })
    .getByRole("checkbox", { exact: true, name: "New issue page" });
  const choosePage = async (newPage: boolean) => {
    await navigateInApp(page, "/settings");
    await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
    await choice.setChecked(newPage);
    await expect(choice).toBeChecked({ checked: newPage });
  };
  const todayControl = page.locator('[data-referenced-by-control="pill"]');
  const newControl = page.locator('[data-referenced-by-control="margin"]');
  const openToday = async () => {
    await navigateInApp(page, `/issues/${PRIMARY_ISSUE}`);
    await expect(page.getByRole("tab", { exact: true, name: "Spec" })).toBeVisible();
    await expect(page.locator(NODE_SELECTORS.issuePage)).toHaveCount(0);
    await openIssueDetails(page);
    await expect(todayControl).toHaveAccessibleName(`Referenced by (${todayCount})`);
  };
  const newCount = todayCount + 1;
  const openNew = async () => {
    await navigateInApp(page, `/issues/${PRIMARY_ISSUE}`);
    await expect(page.locator(NODE_SELECTORS.issuePage)).toBeVisible();
    await openDetails(page);
    await expect(newControl).toHaveAccessibleName(`Referenced by (${newCount})`);
  };
  const openInbox = async () => {
    await navigateInApp(page, `/?item=${encodeURIComponent(replyRowId(thread.id))}`);
    await expect(
      inboxPane(page).getByText("Inbox thread check of the three forms.").first()
    ).toBeVisible();
    await expect(inboxPane(page).getByTestId("inbox-thread-comment")).toBeVisible();
    await expect(page.locator("[data-referenced-by-control]")).toHaveCount(0);
  };
  const citations: string[] = [];
  const addCitation = async (count: number) => {
    const citation = await createComment(PRIMARY_HOST, {
      body: `Three-form cache citation ${count} to dispatch://${PRIMARY_ISSUE}.`,
    });
    citations.push(citation.id);
    corpus.recordDelta(PRIMARY_ISSUE, { comment_block_links: 1, mentions: 1 });
    expect(await corpus.queryQNull(PRIMARY_ISSUE)).toBe(count);
    await awaitStoredCount(count);
  };

  try {
    await readSurface("stored_or_live", todayCount, async () => {
      await navigateInApp(page, `/issues/${PRIMARY_ISSUE}`);
      await expect(page.getByRole("tab", { exact: true, name: "Spec" })).toBeVisible();
      await openIssueDetails(page);
      await expect(todayControl).toHaveAccessibleName(`Referenced by (${todayCount})`);
    });
    await choosePage(true);
    await addCitation(newCount);
    await readSurface("stored", newCount, openNew);

    await choosePage(false);
    const inboxCount = todayCount + 2;
    await addCitation(inboxCount);
    await readSurface(null, inboxCount, openInbox);

    const held = await holdRequests(page, "GET", new RegExp(`${issuePath}(?:\\?|$)`));
    try {
      reads.reset();
      await openToday();
      await sameApp();
      await choosePage(true);
      await openNew();
      await sameApp();
      expect(issueListReads(reads.requests, PRIMARY_ISSUE)).toEqual([]);

      reads.reset();
      await openInbox();
      await sameApp();
    } finally {
      await held.release();
    }
    await expectNothingLater(page, reads, () =>
      expect(inboxPane(page).getByTestId("inbox-thread-comment")).toBeVisible()
    );
    expect(
      reads.requests.filter(
        (request) =>
          request.method === "GET" &&
          new URL(request.path, "http://dispatch").pathname === issuePath
      ),
      "the Inbox must retain its own fresh issue entry after both page entries are drawn again"
    ).toEqual([]);
    expect(issueListReads(reads.requests, PRIMARY_ISSUE)).toEqual([]);
    await sameApp();
  } finally {
    await startup.dispose();
    for (const id of citations) {
      await deleteComment(id);
      corpus.recordDelta(PRIMARY_ISSUE, { comment_block_links: -1, mentions: -1 });
    }
  }
});

// SLOW(>=2s): two issues loaded on both pages, and six counts awaited and measured on each.
test("the count's control keeps its box when the number arrives or changes @corpus @phone", async ({
  browser,
  corpus,
  page,
}, testInfo) => {
  test.setTimeout(120_000);
  const width = await assertProjectViewport(page, testInfo);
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
    const tabs = [
      { kind: "today", tab: page, traffic: watchApiRequests(page) },
      { kind: "new", tab: newPage, traffic: watchApiRequests(newPage) },
    ] as const;

    const expectBoxHeld = async (issue: string, states: readonly CountState[]) => {
      await openIssueOnPage(page, issue, "today");
      await openIssueDetails(page);
      await openIssueOnPage(newPage, issue, "new");
      await openDetails(newPage);
      const last = new Map<IssuePageKind, { drawn: number | null; rects: CountRects }>();
      for (const state of states) {
        await state.act?.();
        for (const { kind, tab, traffic } of tabs) {
          const drawn = state[kind];
          const control = tab.locator(`[data-referenced-by-control="${COUNT_CONTROL[kind]}"]`);
          const words = kind === "new" && drawn !== null ? `(${drawn})` : String(drawn ?? "");
          await expectQueriesSettled(tab, traffic, () =>
            expect(control.locator("[data-referenced-by-count-box]")).toHaveText(words, {
              timeout: 15_000,
            })
          );
          if (drawn !== 0) {
            await expect(control).toHaveAccessibleName(
              drawn === null ? "Referenced by" : `Referenced by (${drawn})`
            );
          }
          const rects = await countRects(tab, COUNT_CONTROL[kind]);
          console.log(
            JSON.stringify({ check: "c-page:box", drawn, issue, page: kind, ...rects, width })
          );
          const before = last.get(kind);
          if (before !== undefined) {
            const change = `${before.drawn ?? "no number"} to ${drawn ?? "no number"}`;
            expectRectsHeld(before.rects, rects, `${kind} page at ${width} px, ${change}`);
          }
          last.set(kind, { drawn, rects });
        }
      }
    };

    const counted = await corpus.queryQNull(PRIMARY_ISSUE);
    await expectBoxHeld(PRIMARY_ISSUE, [
      { new: counted, today: counted },
      {
        act: async () => {
          await createComment(PRIMARY_HOST, {
            body: `Box stability citation to dispatch://${PRIMARY_ISSUE}.`,
          });
          corpus.recordDelta(PRIMARY_ISSUE, { comment_block_links: 1, mentions: 1 });
          expect(await corpus.queryQNull(PRIMARY_ISSUE)).toBe(counted + 1);
        },
        new: counted + 1,
        today: counted + 1,
      },
    ]);

    const project = `BOX${Math.floor(100 + Math.random() * 899)}`;
    await createProject({ key: project, name: `Count box ${project}` });
    const host = await createIssue({ project, title: "Issue that cites the uncited one" });
    const uncited = `${project}-2`;
    try {
      await holdBacklinkIssues([uncited]);
      const issue = await createIssue({ project, title: "Uncited issue" }, { login: "bob" });
      expect(issue.key).toBe(uncited);
      await reserveDocumentForAuthor(issue.primary_artifact_id);
      expect(await queryQNull(uncited), `${uncited} must have no reference alice may see`).toBe(0);
      expect(
        (await readStoredCounts([uncited]))[uncited]?.stored,
        `the worker counted ${uncited} through its hold`
      ).toBe(false);

      let citation = "";
      await expectBoxHeld(uncited, [
        { new: null, today: 0 },
        { act: () => releaseBacklinkHold([uncited]), new: 0, today: 0 },
        {
          act: async () => {
            const body = `Box stability citation to dispatch://${uncited}.`;
            citation = (await createComment(host.key, { body })).id;
          },
          new: 1,
          today: 1,
        },
        { act: () => deleteComment(citation), new: 0, today: 0 },
      ]);
    } finally {
      await releaseBacklinkHold([uncited]);
    }
  } finally {
    await newCtx.close();
  }
});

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
      const reads = await watchLoad(tab);
      await expectNothingLater(tab, reads, () => openIssueOnPage(tab, PRIMARY_ISSUE, pageKind));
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

  test("against a server of the base, each page reads the issue once more and draws what that read answers @corpus @phone", async ({
    browser,
    page,
  }, testInfo) => {
    const width = await assertProjectViewport(page, testInfo);
    const path = `/api/v1/issues/${PRIMARY_ISSUE}`;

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
        const reads = await watchLoad(tab);
        await expectNothingLater(tab, reads, () => openIssueOnPage(tab, PRIMARY_ISSUE, pageKind));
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
