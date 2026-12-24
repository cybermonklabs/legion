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
import { expectNothingLater, watchApiRequests, watchLoad } from "./traffic";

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

test("count 5 and list 1 stay apart @corpus @phone", async ({ page }, testInfo) => {
  await assertProjectViewport(page, testInfo);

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
});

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
  const expectedCount = await corpus.queryQNull(PRIMARY_ISSUE);
  await expect
    .poll(async () => (await readStoredCounts([PRIMARY_ISSUE]))[PRIMARY_ISSUE]?.count, {
      timeout: 30_000,
    })
    .toBe(expectedCount);

  const reads = await watchLoad(page);

  await expectNothingLater(page, reads, () => openIssueOnPage(page, PRIMARY_ISSUE, "today"));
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

  reads.reset();
  await page.evaluate(() => {
    window.localStorage.setItem("dispatch.issue.page:alice", "outline");
  });
  await expectNothingLater(page, reads, async () => {
    await page.goto(`/issues/${PRIMARY_ISSUE}`);
    await expect(page.locator(NODE_SELECTORS.issuePage)).toBeVisible();
  });
  const newIssueReads = reads.requests
    .filter((r) => r.method === "GET")
    .map((r) => new URL(r.path, "http://dispatch"))
    .filter((u) => u.pathname === `/api/v1/issues/${PRIMARY_ISSUE}`);
  expect(newIssueReads.some((u) => u.searchParams.get("referenced_by_count") === "stored")).toBe(
    true
  );

  reads.reset();
  await expectNothingLater(page, reads, async () => {
    await page.goto(`/?item=${encodeURIComponent(replyRowId(thread.id))}`);
    await expect(
      inboxPane(page).getByText("Inbox thread check of the three forms.").first()
    ).toBeVisible();
  });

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

test("the count's control keeps its box when the number arrives or changes @corpus @phone", async ({
  browser,
  corpus,
  page,
}, testInfo) => {
  const width = await assertProjectViewport(page, testInfo);
  const beforeCount = await corpus.queryQNull(PRIMARY_ISSUE);

  await openIssueOnPage(page, PRIMARY_ISSUE, "today");
  await openIssueDetails(page);
  const pill = page.locator('[data-referenced-by-control="pill"]');
  await expect(pill).toHaveAccessibleName(`Referenced by (${beforeCount})`);
  const pillBefore = await countBoxRect(page, "pill");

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
