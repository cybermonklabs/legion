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

import { closeSync, fstatSync, openSync, readSync, statSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";

import type { Request, Response } from "@playwright/test";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import type { LiveServerFrame } from "../web/src/api/types";
import { ASK_FORM_WORDS } from "../web/src/features/ask-body/ask-body-words";
import { blockedByControlName } from "../web/src/features/issue-page/details-names";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { CONTROL_LABELS, STATE_LINES } from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { statusText } from "../web/src/features/project/board-model";
import { listedSession, setLiveSessions } from "./agents";
import {
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createProject,
  editArtifact,
  getArtifact,
  getIssue,
  type IssueUpload,
  listIssues,
  markInsertSuggestion,
  patchIssue,
  removeTestArtifact,
  requestApproval,
  userHeaders,
} from "./api";
import { AWAITED_SAVE_ROWS, awaitedSaveCases, type IssuePageKind } from "./awaited-saves";
import { soloRuns, TURNS_TEST_TIMEOUT_MS, turnsFromEnvironment } from "./awaited-turns";
import {
  CORPUS_ARM_NAMES,
  CORPUS_ISSUES,
  CORPUS_PROJECTS,
  COUNT_WORK_SQL,
  type CorpusArmDelta,
  type CorpusFixture,
  type CorpusIssueArms,
  corpusHostOf,
  expect,
  type Locator,
  type Page,
  queryQNull,
  readCorpusArms,
  readStoredCounts,
  type TestInfo,
  test,
} from "./corpus-test";
import {
  byCss,
  byRole,
  byTestId,
  cssString,
  type DrawnStamps,
  type DrawnTarget,
  type DrawnWhen,
  toBeHidden,
  toBeVisible,
  toContainText,
  toHaveCount,
  toHaveValue,
  watchDrawn,
} from "./drawn-watch";
import {
  connectedDot,
  documentEditor,
  typeAtEnd,
  VERSIONS_LIST,
  VERSIONS_TRIGGER,
  versionsList,
} from "./editor";
import {
  awaitEventFeedFlush,
  awaitPreparationQuiet,
  installEventFeedFlushWatcher,
  type PreparationQuiet,
  type RequestWindowRecord,
  type WindowApiRequest,
  windowRequestLine,
} from "./event-feed-flush";
import { barAction } from "./filters";
import { inboxPane } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { issueDetailsRow, openIssueDetails } from "./issue-details";
import { closeDetails, gotoIssue, openDetails } from "./issue-page";
import { SELECTORS as NODE_SELECTORS, nodeRow, nodeRows } from "./issue-page-g";
import { detailsRow } from "./issue-page-h";
import { childRow, openPreset } from "./issue-page-i";
import { composerField, composerTarget } from "./issue-page-l";
import { focusedRowFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { expectHeaderDrawn, issueHeader } from "./issue-page-p";
import {
  CHOOSER,
  loadThreads,
  NEW_THREAD,
  NEW_THREAD_BOX,
  newThreadPanel,
  openedRecord,
  recordBox,
  SEND,
  SELECTORS as THREAD_SELECTORS,
  THREADS,
  threadsList,
} from "./issue-page-threads";
import { type LiveSockets, watchLiveSockets } from "./live-socket-watch";
import { sql } from "./psql";
import { navigateInApp, pastePicture } from "./sends";
import { sessionIds } from "./session-ids";
import { expandedState, settledState, settledValue } from "./settled";
import { expectLoadSettled, type QuietWatch, watchApiRequests, watchInFlight } from "./traffic";

const PRIMARY_ISSUE = CORPUS_ISSUES[0] ?? "SHAPEA-1";
const PRIMARY_HOST = corpusHostOf(PRIMARY_ISSUE);
const AWAITED_SAVE_RUNS = 10;

interface LayoutShiftWindow extends Window {
  __dispatchCls?: number;
}

interface FirstShownWindow extends Window {
  __dispatchCountFirstShown?: Promise<string | null>;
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

/** How the server's log names a request's line (`accesslog.Message`). */
const ACCESS_LOG_MESSAGE = "dispatch: request";
/** How long a reader of the server's log waits for a request's line, and how often it reads. */
const ACCESS_LOG_WAIT_MS = 5_000;
const ACCESS_LOG_POLL_MS = 25;
/** One `key=value` of a line of slog's text handler: a quoted value is a Go string literal. */
const LOG_FIELD = /(?:^|\s)([\w.]+)=("(?:[^"\\]|\\.)*"|\S*)/g;

/** One request's line of the server's access log (`accesslog.go`'s `write`). */
interface AccessLine {
  /** `count_source` (`stored`, `live` or `none`) where the line holds one: an issue read. */
  readonly countSource: string | null;
  /** `db_ms` and `db_calls`: the request's time in the database and the statements it sent. */
  readonly dbCalls: number;
  readonly dbMs: number;
  readonly elapsedMs: number;
  readonly method: string;
  /** The escaped path, without the query. */
  readonly path: string;
}

/** A request whose line a case reads: its method and its path, without the query. */
interface LoggedRequest {
  readonly method: string;
  readonly path: string;
}

/** The server's text log, which the Job names in `DISPATCH_E2E_SERVER_LOG`. A case that reads it
 *  takes its time from the server's own line and from nothing else, so without it the case fails. */
function serverLogPath(): string {
  const path = process.env.DISPATCH_E2E_SERVER_LOG;
  if (!path) {
    throw new Error(
      "this case reads each request's time from the server's access log: set DISPATCH_E2E_SERVER_LOG to the server's text log"
    );
  }
  return path;
}

/** The server log's length in bytes now, which a line written after this begins at or after:
 *  taken before the action whose lines a case reads. */
function serverLogOffset(): number {
  return statSync(serverLogPath()).size;
}

/** The access lines written whole to the server's log since `offset`, in the order written. */
function accessLinesSince(offset: number): AccessLine[] {
  const fd = openSync(serverLogPath(), "r");
  let text: string;
  try {
    const bytes = Buffer.alloc(Math.max(0, fstatSync(fd).size - offset));
    text = bytes.subarray(0, readSync(fd, bytes, 0, bytes.length, offset)).toString("utf8");
  } finally {
    closeSync(fd);
  }
  const lines: AccessLine[] = [];
  // A line still being written has no newline yet, so it is read the next time.
  for (const line of text.slice(0, text.lastIndexOf("\n") + 1).split("\n")) {
    const fields = new Map<string, string>();
    for (const [, key, raw] of line.matchAll(LOG_FIELD)) {
      if (key !== undefined && raw !== undefined) fields.set(key, raw);
    }
    const value = (key: string): string | undefined => {
      const raw = fields.get(key);
      return raw?.startsWith('"') ? (JSON.parse(raw) as string) : raw;
    };
    if (value("msg") !== ACCESS_LOG_MESSAGE) continue;
    const elapsedMs = Number(value("elapsed_ms"));
    const method = value("method");
    const path = value("path");
    if (!Number.isFinite(elapsedMs) || method === undefined || path === undefined) {
      throw new Error(
        `an access line of the server's log lacks its method, path or elapsed_ms: ${line}`
      );
    }
    lines.push({
      countSource: value("count_source") ?? null,
      dbCalls: Number(value("db_calls")),
      dbMs: Number(value("db_ms")),
      elapsedMs,
      method,
      path,
    });
  }
  return lines;
}

/** Reads the server's access lines written since `offset` until each of `wanted`, in order, has a
 *  line of its own: the first line after `offset` with its method and path that no request before
 *  it took. A request's line is written once its answer ends, so the client can hold the answer
 *  before the line is there: the log is read every `ACCESS_LOG_POLL_MS` for up to
 *  `ACCESS_LOG_WAIT_MS`, and then the read fails, naming the request it found no line for.
 *  Answers every access line read, and the line each of `wanted` took, in its order. */
async function awaitAccessLines(
  offset: number,
  wanted: readonly LoggedRequest[]
): Promise<{ readonly lines: readonly AccessLine[]; readonly taken: readonly AccessLine[] }> {
  const deadline = performance.now() + ACCESS_LOG_WAIT_MS;
  for (;;) {
    const lines = accessLinesSince(offset);
    const free: (AccessLine | undefined)[] = [...lines];
    const taken: AccessLine[] = [];
    for (const request of wanted) {
      const at = free.findIndex(
        (line) => line?.method === request.method && line.path === request.path
      );
      const line = free[at];
      if (line === undefined) break;
      taken.push(line);
      free[at] = undefined;
    }
    if (taken.length === wanted.length) return { lines, taken };
    if (performance.now() >= deadline) {
      // taken stops short of wanted here, so wanted[taken.length] is the request with no line.
      const missing = wanted[taken.length];
      throw new Error(
        `the server's log ${serverLogPath()} holds no line of ${missing?.method} ${missing?.path} written after byte ${offset} within ${ACCESS_LOG_WAIT_MS / 1000} s`
      );
    }
    // A request's line is written after its answer, and nothing announces the write, so the log
    // is read again after a short pause.
    await sleep(ACCESS_LOG_POLL_MS);
  }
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

/**
 * Records in the page, from its next load on, the accessible name (`aria-label`) of the count
 * control `selector` names in the first animation frame in which one of its elements is shown,
 * shown as `drawn-watch.ts` reads it: `checkVisibility` with `visibility` read, and a non-empty
 * box. Each frame's callback reads the control until then, so neither an element mounted hidden
 * nor a name that a later change replaced before any frame drew it is taken for what the reader
 * first saw. Call it before the page loads; what it answers waits in the page for that frame.
 */
async function watchFirstShownCount(
  page: Page,
  selector: string
): Promise<() => Promise<string | null | undefined>> {
  await page.addInitScript((selector) => {
    const first = Promise.withResolvers<string | null>();
    (window as FirstShownWindow).__dispatchCountFirstShown = first.promise;
    const shown = (element: Element): boolean => {
      if (!element.checkVisibility({ visibilityProperty: true })) return false;
      const box = element.getBoundingClientRect();
      return box.width > 0 && box.height > 0;
    };
    const frame = () => {
      const control = [...document.querySelectorAll(selector)].find(shown);
      if (control === undefined) requestAnimationFrame(frame);
      else first.resolve(control.getAttribute("aria-label"));
    };
    requestAnimationFrame(frame);
  }, selector);
  return () =>
    page.evaluate(async () => await (window as FirstShownWindow).__dispatchCountFirstShown);
}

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

// Every act targets the large issue `PRIMARY_ISSUE`: what a run saves cites it, or changes one of
// its counted relations (its children, the issues that wait on it, its documents). A run makes
// what its act needs afresh, through `e2e/api.ts` or through the page where the API has no such
// write, loads the page, and waits for it to draw what the act starts from; only the act's last
// input - the click, key or paste that saves - to the drawn saved result is timed, by the page's
// own clock for every act on both pages: a watch in the page stamps the input event and the frame
// that draws the result (`drawn-watch.ts`, `PreparedAct.drawnWhen`). An act whose result needs
// reads the page does not hold is held to three limits read in that clock too (`PageClock`). The
// issues a run makes for itself are in the corpus's first project, whose next key is past the
// seed's.

const AWAITED_PROJECT = CORPUS_PROJECTS[0];
/** Whether the run is against `main`'s server and web (`DISPATCH_E2E_CORPUS_MAIN=1`, which the
 *  timing case reads too): each act is then timed and printed as on head and held to no limit,
 *  since the Job holds each save's p90 at the server on head to its p90 on `main` itself. */
const AWAITED_ON_MAIN = process.env.DISPATCH_E2E_CORPUS_MAIN === "1";
/** How every saved item names the large issue. */
const CITATION = `dispatch://${PRIMARY_ISSUE}`;
/** What the corpus documents an awaited save writes (`pmdoc/testdata/corpus/awaited-save-*.md`)
 *  are written for: the run `run-01` on the issue `CORE-1`, which `inRun` replaces. */
const SHAPE_TAG = "run-01";
const SHAPE_KEY = "CORE-1";

/** `shape`, a corpus document an awaited save writes, read through the one fixture table, rewritten
 *  into this run as `bare-references.e2e.ts` rewrites its table into its world: the run's `tag` in
 *  place of `SHAPE_TAG` and `key` in place of `SHAPE_KEY`. Fails where the document holds no
 *  `SHAPE_TAG`, since nothing of it would then be this run's. */
function inRun(shape: string, tag: string, key = SHAPE_KEY): string {
  if (!shape.includes(SHAPE_TAG)) {
    throw new Error(`setup: an awaited save's corpus document holds no ${SHAPE_TAG}: ${shape}`);
  }
  return shape.replaceAll(SHAPE_TAG, tag).replaceAll(SHAPE_KEY, key);
}

/** The agent that asks the questions and requests the approvals a person answers here: a person
 *  answers an agent's question, and an approval request waits on the issue's assignee. */
const ASKER = {
  actor: { id: "awaited-save-asker", kind: "session" as const },
  as: "agent" as const,
};

/** What a step moves on the large issue's arms (`CorpusIssueArms`): `arms` exactly, and with
 *  `alone` nothing else. Without `alone` the step also moves rows that Dispatch derives from it
 *  and no act can name ahead: the comments a status change leaves, a closed issue's withdrawn
 *  question, the blocks and tuples a document's settlement writes. */
interface ArmMoves {
  readonly alone: boolean;
  readonly arms: CorpusArmDelta;
}

const NOTHING: ArmMoves = { alone: true, arms: {} };
const COMMENT_CITATION: ArmMoves = { alone: true, arms: { comment_block_links: 1, mentions: 1 } };

/** One run of one case. */
interface AwaitedRun {
  readonly page: Page;
  readonly pageKind: IssuePageKind;
  /** The `iphone` project's 390 px, where a few controls are behind a panel the act opens first. */
  readonly phone: boolean;
  /** Names what this run writes, so no earlier run's item is found in its place. */
  readonly tag: string;
  /** The page's live sockets since the case began (`watchLiveSockets`). */
  readonly liveSockets: LiveSockets;
  /** What the page has had in flight since the case began (`watchInFlight`). */
  readonly traffic: QuietWatch;
}

/** The three limits of 200 ms each that hold an act whose result needs reads the page does not
 *  hold (c-page, Verification v20), by their key in `PageClockTimes.limits`, each with what it
 *  spans. */
const READ_LIMITS = {
  drawn_after_read_ms: "from the last re-read's answer to the drawn result",
  read_sent_ms: "from the save's answer to the first re-read the page sends",
  sign_ms: "from the click to the page showing it took the act",
} as const;

/** What an act's page clock reads: its three limits (`READ_LIMITS`). The act's own time is the
 *  drawn watch's, as every act's is (`PreparedAct.drawnWhen`). */
type PageClockKey = keyof typeof READ_LIMITS;

/** What an act's page clock read, in ms of the page's `performance.now()`. */
interface PageClockTimes {
  /** Each value, or null where the record cannot give it. */
  readonly limits: Readonly<Record<PageClockKey, number | null>>;
  /** Why each null of `limits` is null, by its key. */
  readonly missing: Readonly<Partial<Record<PageClockKey, string>>>;
}

/** Reads an act's three limits (`READ_LIMITS`) in the page's own clock, the drawn watch's. */
interface PageClock {
  /** Starts the page's recorder, untimed, just before the save. */
  readonly install: () => Promise<void>;
  /** Stops the recorder once the act is drawn, and answers what it read. */
  readonly read: () => Promise<PageClockTimes>;
}

/** A run set up to the act's last input. */
interface PreparedAct {
  /** The corpus issue whose count the act changes, which the run reads Q(NULL) of before and
   *  after the act: the large issue where none is named. The plan has each act run on a corpus
   *  issue whose count it changes; an act written on the issue's own page takes a small one, since
   *  main's save of such an act on the large issue takes more than 200 ms at the server by itself
   *  (a status move that unlinks a child of SHAPEA-1, 65 children: p50 214 ms on the base). */
  readonly target?: string;
  /** What making the run's own items moved on the large issue. */
  readonly setup: ArmMoves;
  /** Untimed steps taken after the large issue's count is read and after every untimed wait of
   *  the run, as the act's last steps before the measurement's setup and its input, for an act
   *  whose setup would reach the count by itself if it were taken earlier. */
  readonly ready?: () => Promise<void>;
  /** The act's last input. */
  readonly save: () => Promise<void>;
  /** The act's own locator expects of the saved result the row names, run once the watch of
   *  `drawnWhen` has seen it drawn, so they resolve at once and time nothing. */
  readonly drawn: () => Promise<void>;
  /** The saved result the row names, as the condition the page's own watch evaluates
   *  (`drawn-watch.ts`): the condition `drawn` expects, every part of it. The act's time runs
   *  from its input event to the frame that draws the result, both on the page's clock. */
  readonly drawnWhen: DrawnWhen;
  /** Where the act's result needs reads the page does not hold, the page's recorder of the three
   *  limits it is held to (`READ_LIMITS`), on the same clock as the watch. */
  readonly pageClock?: PageClock;
  /** What the act moves on the large issue. */
  readonly moves: ArmMoves;
  /** Fails where what changed the count the run reads after the act was written before the act's
   *  input, by a step of `ready` the server settled by itself: run once that change has landed. */
  readonly changedBySave?: () => Promise<void>;
  /** Puts back what the next run must find as the case began, once the act is read. */
  readonly after?: () => Promise<void>;
  /** What `after` moves on the large issue, where it moves anything: held to it, and recorded,
   *  from the arms the act's own record read. */
  readonly afterMoves?: ArmMoves;
}

interface AwaitedAct {
  /** Runs once before the case's first run, and answers what puts back what it changed. */
  readonly beforeRuns?: () => Promise<() => Promise<void>>;
  readonly prepare: (run: AwaitedRun) => Promise<PreparedAct>;
}

type IssueInput = Parameters<typeof createIssue>[0];

/** An issue of the run's own, which `force` takes past Dispatch's guard against a likely
 *  duplicate: each run's title differs from the run before it by the run's number alone. */
function awaitedIssue(tag: string, fields: Omit<IssueInput, "force" | "project" | "title"> = {}) {
  return createIssue({
    ...fields,
    force: true,
    project: AWAITED_PROJECT,
    title: `Awaited save ${tag}`,
  });
}

/** The id of `issue`'s primary document, which every issue the API makes holds. */
function primaryDocument(issue: {
  readonly key: string;
  readonly primary_artifact_id?: string | null;
}): string {
  const id = issue.primary_artifact_id;
  if (!id) throw new Error(`${issue.key} holds no primary document`);
  return id;
}

/** A small corpus issue: the first child of the large issue by its number, which the corpus seeds
 *  with no document beyond its spec, no child and no other issue citing it. */
async function smallCorpusIssue(): Promise<string> {
  const children = (await listIssues(AWAITED_PROJECT))
    .filter((issue) => issue.parent === PRIMARY_ISSUE)
    .map((issue) => issue.key)
    .sort((a, b) => Number(a.split("-")[1]) - Number(b.split("-")[1]));
  const first = children[0];
  if (first === undefined) throw new Error(`${PRIMARY_ISSUE} holds no child in the corpus`);
  return first;
}

/** Loads `key` on the page `pageKind` names, with the new page already turned on for the
 *  context: today's page at its tab `todayTab` once its title is drawn, and the new page's
 *  outline once its read of the issue has answered (`gotoIssue`). */
async function loadIssue(
  page: Page,
  pageKind: IssuePageKind,
  key: string,
  todayTab = "conversation"
): Promise<void> {
  if (pageKind === "new") {
    await gotoIssue(page, `/issues/${key}/conversation`);
    return;
  }
  await page.goto(`/issues/${key}/${todayTab}`);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
}

/** One turn of today's Conversation that holds `words`: the turn draws a citation as the issue's
 *  name, so a turn is found by words of its own text before the citation. */
function conversationTurn(page: Page, words: string): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ hasText: words });
}

// The new page's parts as the drawn watch reads them, each as the e2e helper named beside it
// reads it with a locator.

/** The new page's root (`issue-page-g.ts`'s `issuePage`). */
const NEW_PAGE = byCss(NODE_SELECTORS.issuePage);
/** Its header (`issue-page-p.ts`'s `issueHeader`). */
const NEW_HEADER = byCss("header[data-issue-header]", { within: NEW_PAGE });
/** Its outline (`issue-page-g.ts`'s `tree`). */
const OUTLINE = byRole("tree", { has: CONTROL_LABELS.tree }, { within: NEW_PAGE });
/** The record opened in its Threads view (`issue-page-threads.ts`'s `openedRecord`). */
const OPENED_RECORD = byCss(THREAD_SELECTORS.record, {
  within: byRole("region", { exact: THREADS }, { within: NEW_PAGE }),
});

/** A row of the outline, by its node's id (`issue-page-g.ts`'s `nodeRow`). */
function nodeRowTarget(id: string): DrawnTarget {
  return byCss(`${NODE_SELECTORS.nodeRow}[data-node-id=${cssString(id)}]`, { within: NEW_PAGE });
}

/** A row of Details, by its label's words (`issue-page-h.ts`'s `detailsRow`). */
function detailsRowTarget(label: string): DrawnTarget {
  return byCss("[data-margin-section] > div > div", {
    holding: byCss("*", { text: { exact: label } }),
    within: byTestId("issue-margin"),
  });
}

/** Shuts today's review panel where it is open over the page at 390 px, as
 *  `artifacts.e2e.ts` does before it reaches the Artifacts tab's controls. */
async function shutReviewPanel(page: Page): Promise<void> {
  const toggle = page.getByRole("button", { name: /review panel/i });
  if ((await expandedState("the review panel", toggle)) === "open") await toggle.click();
}

/** Clears today's margin off the Artifacts tab's controls: at 390 px its review panel
 *  (`shutReviewPanel`), and at 1440 px the comment margin, which the large issue's open question
 *  fills and which lies over the tab's Upload (`artifacts.e2e.ts`'s Hide margin and its rail). */
async function clearMargin(page: Page, phone: boolean): Promise<void> {
  if (phone) {
    await shutReviewPanel(page);
    return;
  }
  // The margin stays hidden for the context once a run hid it.
  const hide = page.getByRole("button", { name: "Hide margin" });
  const rail = page.getByTestId("margin-rail");
  const state = await settledState("today's comment margin", [
    ["shown", hide],
    ["hidden", rail],
  ]);
  if (state === "shown") await hide.click();
  await expect(rail).toBeVisible();
}

/** The large issue's arms, read until two reads agree, so a write still landing is not read
 *  half done. */
function largeIssueArms(): Promise<CorpusIssueArms> {
  return settledValue(`${PRIMARY_ISSUE}'s arms`, async () => {
    const arms = (await readCorpusArms([PRIMARY_ISSUE]))[PRIMARY_ISSUE];
    if (arms === undefined) throw new Error(`the corpus holds no ${PRIMARY_ISSUE}`);
    return arms;
  });
}

/** Fails unless `step` moved the large issue's arms, since `before`, as `moves` says, then
 *  records what it moved, so each later run's `corpus.verify()` holds the corpus to it; answers
 *  the arms read. A step with `alone` names everything it moves, so what it records is what it
 *  names. */
async function recordMoves(
  corpus: CorpusFixture,
  step: string,
  before: CorpusIssueArms,
  moves: ArmMoves
): Promise<CorpusIssueArms> {
  const after = await largeIssueArms();
  const moved: CorpusArmDelta = {};
  const named: CorpusArmDelta = {};
  const expected: CorpusArmDelta = {};
  for (const arm of CORPUS_ARM_NAMES) {
    moved[arm] = after[arm] - before[arm];
    if (moves.alone || moves.arms[arm] !== undefined) {
      named[arm] = moved[arm];
      expected[arm] = moves.arms[arm] ?? 0;
    }
  }
  expect(named, `${step} moved ${PRIMARY_ISSUE}'s arms otherwise than it names`).toEqual(expected);
  corpus.recordDelta(PRIMARY_ISSUE, moved);
  return after;
}

/** Watches, from before the save, for the page's own upload to `issue`
 *  (`POST /api/v1/issues/{key}/artifacts`), so the run reads the artifact its own upload stored
 *  from that upload's answer and never looks one up by name or in a list. Answers the read of
 *  that artifact, which ends the watch and fails unless the run sent exactly one such upload and
 *  the server stored it. */
function watchUpload(page: Page, issue: string): () => Promise<IssueUpload["artifact"]> {
  const path = `/api/v1/issues/${issue}/artifacts`;
  const answers: Response[] = [];
  const answered = (response: Response) => {
    if (response.request().method() === "POST" && new URL(response.url()).pathname === path) {
      answers.push(response);
    }
  };
  page.on("response", answered);
  return async () => {
    page.off("response", answered);
    const [answer, ...more] = answers;
    if (answer === undefined || more.length > 0) {
      throw new Error(`the run sent ${answers.length} uploads to ${issue}, want its act's one`);
    }
    expect(answer.status(), `the run's upload to ${issue}`).toBe(201);
    return ((await answer.json()) as IssueUpload).artifact;
  };
}

/** How long the page must have had nothing in flight once it has taken a removal in, before the
 *  run goes on (`removeUpload`). */
const REMOVAL_QUIET_MS = 500;

/** Resolves once one of the page's open live sockets receives the `artifact.removed` event of the
 *  artifact `id` (`LiveEventFrame`), which is the page taking the removal in. Called before the
 *  removal, so the frame cannot come first. */
function removalFrame(liveSockets: LiveSockets, id: string): Promise<unknown> {
  const sockets = [...liveSockets.open];
  if (sockets.length === 0) {
    throw new Error(`the page holds no open live socket to take the removal of ${id} from`);
  }
  return Promise.any(
    sockets.map((socket) =>
      socket.waitForEvent("framereceived", {
        predicate: ({ payload }) => {
          const frame = JSON.parse(String(payload)) as LiveServerFrame;
          return (
            frame.type === "event" &&
            frame.event.type === "artifact.removed" &&
            frame.event.payload.artifact.id === id
          );
        },
        timeout: 30_000,
      })
    )
  );
}

/**
 * Removes `artifact`, which the run's own upload stored (`watchUpload`), once the act is read,
 * through the test hook (`removeTestArtifact`): `DELETE` removes only a document that is still
 * untouched, and each run must find the page as the first run found it, or the act's time grows
 * with run order on both servers. Then waits until the page has taken the removal in - its live
 * socket's `artifact.removed` frame, and `gone` drawn gone where the page draws the artifact - and
 * has had nothing in flight for `REMOVAL_QUIET_MS`, so the reads that frame sends land before the
 * next run's timed window.
 */
async function removeUpload(
  { liveSockets, traffic }: AwaitedRun,
  artifact: IssueUpload["artifact"],
  gone?: Locator
): Promise<void> {
  await Promise.all([removalFrame(liveSockets, artifact.id), removeTestArtifact(artifact.id)]);
  if (gone !== undefined) await expect(gone).toHaveCount(0);
  await expectLoadSettled(
    traffic,
    REMOVAL_QUIET_MS,
    `the page never went quiet after it took in the removal of ${artifact.slug}`
  );
}

/**
 * The act of each row of `AWAITED_SAVE_ROWS`, by its id, on each page the row names. Every
 * locator is one an existing spec drives the same act with, or the component's own name for it;
 * each act's comment names where.
 */
const AWAITED_ACTS: Readonly<Record<string, AwaitedAct>> = {
  // A child of the run's own takes the large issue as its parent: today's from its header's
  // Details (`issue.e2e.ts`'s parent rows, `IssueHeaderForms.tsx`), the new page's from Details'
  // Parent row (`issue-page-h.e2e.ts`'s "(9) TWO's parent", `IssueMargin.tsx`).
  "set-or-clear-parent": {
    prepare: async ({ page, pageKind, tag }) => {
      const child = await awaitedIssue(tag);
      await loadIssue(page, pageKind, child.key);
      const row =
        pageKind === "today"
          ? {
              box: issueDetailsRow(page, "parent").getByLabel("Parent", { exact: true }),
              drawnScope: byTestId("issue-details-parent", { within: byTestId("issue-header") }),
              open: "None, set parent issue",
              save: "Save parent",
              scope: issueDetailsRow(page, "parent"),
              where: "the header Details' Parent row",
            }
          : {
              box: detailsRow(page, PROPERTY_LABELS.parent).getByLabel(PROPERTY_LABELS.parent, {
                exact: true,
              }),
              drawnScope: detailsRowTarget(PROPERTY_LABELS.parent),
              open: CONTROL_LABELS.set_parent,
              save: CONTROL_LABELS.save_parent,
              scope: detailsRow(page, PROPERTY_LABELS.parent),
              where: "Details' Parent row",
            };
      if (pageKind === "today") await openIssueDetails(page);
      else await openDetails(page);
      await row.scope.getByRole("button", { exact: true, name: row.open }).click();
      await row.box.fill(PRIMARY_ISSUE);
      return {
        drawn: () =>
          expect(row.scope.getByRole("link", { exact: true, name: PRIMARY_ISSUE })).toBeVisible(),
        drawnWhen: {
          name: `the parent's link ${PRIMARY_ISSUE} shown in ${row.where}`,
          parts: [
            toBeVisible(byRole("link", { exact: PRIMARY_ISSUE }, { within: row.drawnScope })),
          ],
        },
        moves: { alone: true, arms: { children: 1 } },
        save: () => row.scope.getByRole("button", { exact: true, name: row.save }).click(),
        setup: NOTHING,
      };
    },
  },

  // An issue of the run's own waits on the large issue, from Details' Blocked by row
  // (`issue-page-h.e2e.ts`'s "(11) TWO's blockers", `BlockedByControl.tsx`).
  "save-blocked-by": {
    prepare: async ({ page, tag }) => {
      const waiter = await awaitedIssue(tag);
      await loadIssue(page, "new", waiter.key);
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
      await row.getByRole("button", { name: blockedByControlName(waiter.key, 0) }).click();
      await row.getByLabel(`Issues ${waiter.key} waits on`, { exact: true }).fill(PRIMARY_ISSUE);
      return {
        drawn: () =>
          expect(row.getByRole("link", { exact: true, name: PRIMARY_ISSUE })).toBeVisible(),
        drawnWhen: {
          name: `the blocker's link ${PRIMARY_ISSUE} shown in Details' Blocked by row`,
          parts: [
            toBeVisible(
              byRole(
                "link",
                { exact: PRIMARY_ISSUE },
                { within: detailsRowTarget(PROPERTY_LABELS.blocked_by) }
              )
            ),
          ],
        },
        moves: { alone: true, arms: { blocked_issues: 1 } },
        save: () =>
          row.getByRole("button", { exact: true, name: CONTROL_LABELS.save_blocked_by }).click(),
        setup: NOTHING,
      };
    },
  },

  "status-move-unlinks-children": statusMoveAct(),

  // A comment citing the large issue, posted on an issue of the run's own: today's from the
  // Conversation's composer (`conversation.e2e.ts`'s sends, its `turn`), the new page's from the
  // box at the foot with Enter (`issue-page-l.ts`'s `sendFromComposer`, `issue-page-l.e2e.ts`'s
  // `expectLandedOn`). Not on the large issue's host, whose page draws the corpus's thousands of
  // citing items again after every send: the act times the save, which changes the large
  // issue's count wherever the citing comment stands.
  "post-citing-item": {
    prepare: async ({ page, pageKind, tag }) => {
      const said = `Awaited save ${tag} cites`;
      const host = await awaitedIssue(tag);
      await loadIssue(page, pageKind, host.key);
      if (pageKind === "today") {
        const composer = page.getByRole("form", { name: "Comment composer" });
        // The draft's pill reads the cited issue's summary 250 ms after the last keystroke
        // (`draft-pills.tsx`'s `useDraftPills`); without this wait that read can land in the act's
        // timed window on either server. The page is loaded afresh (`loadIssue`), so nothing on
        // it has read that summary before the fill.
        const summaryRead = page.waitForResponse(
          (response) =>
            response.request().method() === "GET" &&
            new URL(response.url()).pathname === `/api/v1/issues/${PRIMARY_ISSUE}/summary` &&
            response.status() === 200
        );
        await composer.getByRole("textbox", { name: "Comment" }).fill(`${said} ${CITATION}.`);
        await summaryRead;
        // The pill drawn from that summary, named as the stored record names the reference
        // (`RefLink`): the cited issue's key, then its status's words and its title
        // (`<key>, <status>, <title>`), or its key and title where it draws no status.
        await expect(
          composer
            .getByRole("region", { exact: true, name: "References" })
            .getByRole("link", { name: new RegExp(`^${PRIMARY_ISSUE}[, ]`) })
        ).toBeVisible();
        return {
          drawn: () => expect(conversationTurn(page, said)).toBeVisible(),
          drawnWhen: {
            name: `the comment's turn "${said}" shown in the Conversation`,
            parts: [
              toBeVisible(
                byCss(":scope > li", {
                  text: { has: said },
                  within: byRole("list", { has: "Conversation turns" }),
                })
              ),
            ],
          },
          moves: COMMENT_CITATION,
          save: () => composer.getByRole("button", { exact: true, name: "Send" }).click(),
          setup: NOTHING,
        };
      }
      const field = composerField(page);
      await field.click();
      await field.fill(`${said} ${CITATION}.`);
      return {
        drawn: () => expect(nodeRows(page).filter({ hasText: said }).first()).toBeVisible(),
        drawnWhen: {
          name: `the comment's row "${said}" shown in the outline`,
          parts: [
            toBeVisible(
              byCss(NODE_SELECTORS.nodeRow, { first: true, text: { has: said }, within: NEW_PAGE })
            ),
          ],
        },
        moves: COMMENT_CITATION,
        save: () => field.press("Enter"),
        setup: NOTHING,
      };
    },
  },

  // The reader's own comment on an issue of the run's own, citing nothing, edited to cite the
  // large issue: today's from its Conversation card (`mention-reference.e2e.ts`'s
  // `expandedComment` and `edit`), the new page's from Details' facts of its row, whose Edit aims
  // the box at the foot (`issue-page-m.ts`'s `focusedRowFacts`, `FocusedNodeFacts.tsx`'s Edit).
  // Not on the large issue's host, for the reason the post gives.
  "edit-comment-citation": {
    prepare: async ({ page, pageKind, tag }) => {
      const said = `Awaited save ${tag}`;
      const host = await awaitedIssue(tag);
      const comment = await createComment(host.key, { body: `${said} cites nothing yet.` });
      const edited = `${said} now cites ${CITATION}.`;
      await loadIssue(page, pageKind, host.key);
      if (pageKind === "today") {
        const cardCss = `[data-turn=${cssString(`comment:${comment.id}`)}]`;
        const card = page.locator(cardCss);
        const cardTarget = byCss(cardCss);
        await card.getByRole("button", { name: "Expand thread" }).click();
        await card.getByRole("button", { exact: true, name: "Edit" }).click();
        const field = card.getByRole("textbox", { name: "Edit comment" });
        await field.fill(edited);
        return {
          // At 390 px the page can draw two turns of the one comment after the save, so `.first()`
          // avoids a strict-mode refusal; the edited words drawn in one of them is the saved
          // result.
          drawn: async () => {
            await expect(field).toHaveCount(0);
            await expect(card.filter({ hasText: `${said} now cites` }).first()).toBeVisible();
          },
          drawnWhen: {
            name: `the comment's card closed its edit box and shows "${said} now cites"`,
            parts: [
              toHaveCount(byRole("textbox", { has: "Edit comment" }, { within: cardTarget }), 0),
              toBeVisible({ ...cardTarget, first: true, text: { has: `${said} now cites` } }),
            ],
          },
          moves: COMMENT_CITATION,
          save: () => card.getByRole("button", { exact: true, name: "Save" }).click(),
          setup: NOTHING,
        };
      }
      const facts = await focusedRowFacts(page, comment.id);
      await facts.getByRole("button", { exact: true, name: CONTROL_LABELS.edit }).click();
      await expect(composerTarget(page), "Edit aimed the box at the foot at nothing").toBeVisible();
      // Details is a sheet over the box at 390 px; closing it leaves the box aimed at the edit.
      await closeDetails(page);
      const field = composerField(page);
      await expect(field).toHaveValue(`${said} cites nothing yet.`);
      await field.fill(edited);
      return {
        drawn: () => expect(nodeRow(page, comment.id).first()).toContainText(`${said} now cites`),
        drawnWhen: {
          name: `the comment's row holds "${said} now cites"`,
          parts: [
            toContainText({ ...nodeRowTarget(comment.id), first: true }, `${said} now cites`),
          ],
        },
        moves: COMMENT_CITATION,
        save: () => field.press("Enter"),
        setup: NOTHING,
      };
    },
  },

  // A new thread on an issue of the run's own whose first message cites the large issue, sent to
  // an agent the thread's chooser lists, from Threads' New thread (`issue-page-threads.e2e.ts`'s
  // New thread rows, `issue-page-threads.ts`'s `newThreadPanel` and `openedRecord`,
  // `threads/MessageBox.tsx`).
  "new-message-thread": {
    beforeRuns: async () => {
      await setLiveSessions([listedSession(sessionIds.planner, "Planner")]);
      return async () => {};
    },
    prepare: async ({ page, tag }) => {
      const said = `Awaited save ${tag} cites`;
      // On an issue of the run's own, for the reason the post gives.
      const host = await awaitedIssue(tag);
      await loadThreads(page, host.key);
      await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
      const panel = newThreadPanel(page);
      const party = panel
        .getByRole("listbox", { exact: true, name: CHOOSER })
        .locator(`[data-thread-party="session:${sessionIds.planner}"]`);
      await party.click();
      await expect(party).toHaveAttribute("aria-selected", "true");
      await panel
        .getByRole("textbox", { exact: true, name: NEW_THREAD_BOX })
        .fill(`${said} ${CITATION}.`);
      const send = panel.getByRole("button", { exact: true, name: SEND });
      await expect(send).toBeEnabled();
      return {
        drawn: () => expect(openedRecord(page)).toContainText(said),
        drawnWhen: {
          name: `the opened record holds "${said}"`,
          parts: [toContainText(OPENED_RECORD, said)],
        },
        moves: { alone: true, arms: { mentions: 1, message_block_links: 1 } },
        save: () => send.click(),
        setup: NOTHING,
      };
    },
  },

  // An agent's question on an issue of the run's own, which waits on its assignee, answered with
  // words that cite the large issue: today's from its Conversation turn (`answers.e2e.ts`'s turn,
  // `pictures.e2e.ts`'s "Your answer" and Answer), the new page's from the question's record in
  // Threads, which draws the ask's body (`issue-page-threads.e2e.ts`'s open ask answered in its
  // ask body, `ThreadRecord.tsx`'s `DashboardAskBody`): the new page's row Answer only marks the
  // question, and its line at the foot answers no ask (`outline-writer.tsx`'s `answer`). An
  // ask's own references are its question's, so the answer is one more link of its parts alone.
  "answer-decline-clarify-ask": {
    prepare: async ({ page, pageKind, tag }) => {
      const host = await awaitedIssue(tag, { assignee: "alice" });
      const ask = await createAsk(
        host.key,
        { question: `Awaited save ${tag}: which way does it go?` },
        ASKER
      );
      const said = `Awaited save ${tag} answers with`;
      if (pageKind === "today") {
        await loadIssue(page, "today", host.key);
        const turnCss = `[data-turn=${cssString(`ask:${ask.id}`)}]`;
        const turn = page.locator(turnCss);
        const turnTarget = byCss(turnCss);
        await turn.getByLabel(ASK_FORM_WORDS.your_answer).fill(`${said} ${CITATION}.`);
        return {
          drawn: async () => {
            await expect(turn).toContainText("Answered by alice");
            await expect(turn).toContainText(said);
          },
          drawnWhen: {
            name: `the question's turn holds "Answered by alice" and "${said}"`,
            parts: [
              toContainText(turnTarget, "Answered by alice"),
              toContainText(turnTarget, said),
            ],
          },
          moves: { alone: true, arms: { ask_block_links: 1 } },
          save: () =>
            turn.getByRole("button", { exact: true, name: ASK_FORM_WORDS.answer }).click(),
          setup: NOTHING,
        };
      }
      await loadThreads(page, host.key, ask.id);
      const body = openedRecord(page).locator("[data-ask-body]");
      await body.locator("[data-ask-answer]").fill(`${said} ${CITATION}.`);
      return {
        // The settled ask's record draws its answer and a reply box at its foot.
        drawn: async () => {
          await expect(openedRecord(page)).toContainText(said);
          await expect(recordBox(page, "foot")).toHaveCount(1);
        },
        drawnWhen: {
          name: `the opened record holds "${said}" and one reply box at its foot`,
          parts: [
            toContainText(OPENED_RECORD, said),
            toHaveCount(
              byCss(`${THREAD_SELECTORS.box}[data-thread-box="foot"]`, { within: OPENED_RECORD }),
              1
            ),
          ],
        },
        moves: { alone: true, arms: { ask_block_links: 1 } },
        save: () => body.getByRole("button", { exact: true, name: ASK_FORM_WORDS.answer }).click(),
        setup: NOTHING,
      };
    },
  },

  // A picture pasted into the draft of the large issue's own box, which uploads it to the issue
  // and writes its reference into the draft: today's Conversation composer, the new page's box
  // at the foot (`pictures.e2e.ts`'s paste rows, `sends.ts`'s `pastePicture`,
  // `ArtifactUpload.tsx`). The draft is emptied after the act, so no kept draft holds it, and the
  // picture the paste uploaded is removed (`removeUpload`), which takes the large issue's
  // artifacts and versions back down by the one each that the act moved.
  "paste-or-drop-file": {
    prepare: async (run) => {
      const { page, pageKind, tag } = run;
      await loadIssue(page, pageKind, PRIMARY_ISSUE);
      const field =
        pageKind === "today"
          ? page
              .getByRole("form", { name: "Comment composer" })
              .getByRole("textbox", { name: "Comment" })
          : composerField(page);
      // `field`, as the page's drawn watch reads it (`issue-page-l.ts`'s `composerField` on the
      // new page).
      const fieldTarget =
        pageKind === "today"
          ? byRole(
              "textbox",
              { has: "Comment" },
              { within: byRole("form", { has: "Comment composer" }) }
            )
          : byCss("textarea", { visible: true, within: byTestId("issue-composer") });
      await field.click();
      await field.fill("");
      const name = `awaited-${tag}.png`;
      const reference = new RegExp(
        `^!\\[${name.replaceAll(".", "\\.")}\\]\\(dispatch://${PRIMARY_ISSUE}/artifact/[^)]+\\)$`
      );
      const uploaded = watchUpload(page, PRIMARY_ISSUE);
      return {
        after: async () => {
          await field.fill("");
          await removeUpload(run, await uploaded());
        },
        afterMoves: { alone: true, arms: { issue_artifacts: -1, issue_versions: -1 } },
        drawn: () => expect(field).toHaveValue(reference),
        drawnWhen: {
          name: `the ${pageKind === "today" ? "Comment composer's" : "box at the foot's"} field holds the reference of ${name}`,
          parts: [toHaveValue(fieldTarget, reference)],
        },
        moves: { alone: true, arms: { issue_artifacts: 1, issue_versions: 1 } },
        save: () => pastePicture(field, name),
        setup: NOTHING,
      };
    },
  },

  // A document uploaded on a small corpus issue's Artifacts tab, whose count its documents arm
  // holds: the picked file, the corpus document `awaited-save-upload.md` (`inRun`), is staged,
  // and its Upload stores it (`artifacts.e2e.ts`'s "Upload artifact", `confirmUpload` and its
  // `artifact-<slug>` row, with the margin cleared off it). The document the upload stored is
  // removed after the act, and the tab draws its row gone (`removeUpload`); the large issue's
  // arms move with neither.
  "new-document-or-upload": {
    prepare: async (run) => {
      const { page, phone, tag } = run;
      const target = await smallCorpusIssue();
      await loadIssue(page, "today", target, "artifacts");
      await clearMargin(page, phone);
      const name = `awaited-${tag}.md`;
      await page.getByLabel("Upload artifact").setInputFiles({
        buffer: Buffer.from(inRun(fixture("awaited-save-upload").markdown, tag)),
        mimeType: "text/markdown",
        name,
      });
      const upload = page.getByRole("button", { exact: true, name: "Upload" });
      await expect(upload).toBeVisible();
      const uploaded = watchUpload(page, target);
      const rowTestId = `artifact-${name.replace(".", "-")}`;
      return {
        after: async () => {
          const stored = await uploaded();
          await removeUpload(run, stored, page.getByTestId(`artifact-${stored.slug}`));
        },
        afterMoves: NOTHING,
        drawn: () => expect(page.getByTestId(rowTestId)).toContainText(name),
        drawnWhen: {
          name: `the uploaded document's row holds ${name}`,
          parts: [toContainText(byTestId(rowTestId), name)],
        },
        moves: NOTHING,
        save: () => upload.click(),
        setup: NOTHING,
        target,
      };
    },
  },

  // A document the run makes on a small corpus issue's Artifacts tab and removes from its row
  // there while it holds nothing, which is when Dispatch removes one (`document-way-back.e2e.ts`'s
  // `createDocument` and its row's Remove, `DocumentWayBack.tsx`).
  "remove-document-or-file": {
    prepare: async ({ page, phone, tag }) => {
      const target = await smallCorpusIssue();
      const documents = `/issues/${target}/artifacts`;
      await loadIssue(page, "today", target, "artifacts");
      await clearMargin(page, phone);
      // New document lives in the Artifacts tab's control bar, behind its **More** menu below
      // 640 px (`filters.ts`'s `barAction`, as `create-document.e2e.ts` presses it).
      await (await barAction(page, "New document")).click();
      const form = page.getByRole("form", { name: "New document" });
      await form.getByRole("textbox", { name: "Title" }).fill(`Awaited save ${tag}`);
      await form.getByRole("button", { name: "Create" }).click();
      await expect(page).toHaveURL(new RegExp(`${documents}/[^/?#]+$`));
      await expect(documentEditor(page)).toBeAttached();
      const slug = new URL(page.url()).pathname.split("/").at(-1) ?? "";
      await navigateInApp(page, documents);
      await clearMargin(page, phone);
      const row = page.getByTestId(`artifact-${slug}`);
      const remove = row.getByRole("button", { exact: true, name: "Remove" });
      await expect(remove).toBeVisible();
      return {
        drawn: () => expect(row).toHaveCount(0),
        drawnWhen: {
          name: `the document's row artifact-${slug} gone from the Artifacts tab`,
          parts: [toHaveCount(byTestId(`artifact-${slug}`), 0)],
        },
        moves: NOTHING,
        save: () => remove.click(),
        setup: NOTHING,
        target,
      };
    },
  },

  // A version named of a document whose live text holds a citation of the large issue that no
  // version holds yet, from the document's Name version (`doc.e2e.ts`'s "Name this version"
  // dialog and its Version list, `ProofDocument.tsx`'s `nameVersion`). Naming the version
  // settles the typed text into blocks that cite the issue. The room also settles typed text by
  // itself once its last update is a settle delay old, 250 ms in this harness
  // (`DISPATCH_TEST_SETTLE_DELAY`, `e2e/run-server.sh`, in place of `docs.DefaultSettle`'s 2 s),
  // so the citation is typed in `ready`, after the count is read and after every untimed wait of
  // the run, and the dialog is filled at once after it; a run in which the room settled the
  // citation before the timed Save fails (`changedBySave`), since its Save did not write what
  // changed the count. The Version list is the shared single pick (`SpecToolbar.tsx`'s
  // `MultiSelect`), whose closed trigger shows the version on screen and not the list: the named
  // version is read in the open list, as `doc.e2e.ts` reads it (`openVersions`), on both servers
  // alike. The page's own watch opens that list, by the control `openVersions` presses, at the
  // first frame where the dialog is gone (`DrawnWhen.opens`), so that press stands inside the
  // timed span on both servers alike, and no poll from Node of the dialog comes before it.
  "new-version-or-rebuild": {
    prepare: async ({ page, tag }) => {
      const said = `Awaited save ${tag}`;
      const host = await awaitedIssue(tag, { spec: `${said}: a document to name a version of.\n` });
      await loadIssue(page, "today", host.key, "spec");
      await expect(documentEditor(page)).toContainText(said);
      await expect(connectedDot(page)).toHaveText("connected");
      const spec = primaryDocument(host);
      // The spec's newest version before `ready` types the citation.
      const newestBefore = Math.max(
        0,
        ...((await getArtifact(spec)).versions ?? []).map((version) => version.number)
      );
      const dialog = page.getByRole("dialog", { name: "Name this version" });
      const dialogGone = toHaveCount(byRole("dialog", { has: "Name this version" }), 0);
      return {
        // The list opened to read the named version closes before the next run loads its page.
        after: async () => {
          await page.keyboard.press("Escape");
        },
        // The first version written since the citation was typed is the one the timed Save
        // named: a settlement the room ran by itself before it would be an earlier one, unnamed.
        changedBySave: async () => {
          const written = ((await getArtifact(spec)).versions ?? [])
            .filter((version) => version.number > newestBefore)
            .sort((a, b) => a.number - b.number);
          expect(
            written[0],
            `the spec's first version after ${newestBefore} is not the one the timed Save named "${said}": the room settled the typed citation by itself before the Save, so the Save did not write what changed the count`
          ).toMatchObject({ named: true, summary: said });
        },
        // The watch opened the list, so its expects read the open list rather than press its
        // control again, which would close it.
        drawn: async () => {
          await expect(dialog).toHaveCount(0);
          await expect(versionsList(page)).toContainText(said);
        },
        drawnWhen: {
          name: `the Name this version dialog gone, and the Version list lists "${said}"`,
          opens: {
            press: byRole("button", { pattern: VERSIONS_TRIGGER.source }),
            when: [dialogGone],
          },
          parts: [dialogGone, toContainText(byRole("listbox", { has: VERSIONS_LIST }), said)],
        },
        moves: { alone: false, arms: {} },
        ready: async () => {
          await typeAtEnd(page, `Cites ${CITATION}.`);
          await page.getByRole("button", { name: "Name version" }).click();
          await dialog.getByLabel("What changed?").fill(said);
        },
        save: () => dialog.getByRole("button", { name: "Save" }).click(),
        setup: NOTHING,
      };
    },
  },

  // A suggestion on an issue of the run's own whose replacement cites the large issue, accepted:
  // today's from its Conversation card (`threads.e2e.ts`'s "Accept suggestion" and the card it
  // leaves decided, `ThreadCard.tsx`), the new page's from Details' facts of its row
  // (`issue-page-m.ts`'s `focusedRowFacts`, `FocusedNodeFacts.tsx`'s Accept). An accept writes
  // the document's blocks, whose rows the settlement shapes, so the act names none of them.
  "accept-suggestion": {
    prepare: async ({ page, pageKind, tag }) =>
      decideSuggestion(page, pageKind, tag, {
        today: "Accept suggestion",
        new: CONTROL_LABELS.accept,
      }),
  },

  // An insert suggestion on an issue of the run's own whose words cite the large issue, rejected:
  // today's from its Conversation card (`margin.e2e.ts`'s "Reject suggestion", `ThreadCard.tsx`),
  // the new page's from Details' facts of its row (`issue-page-m.ts`'s `focusedRowFacts`,
  // `FocusedNodeFacts.tsx`'s Reject). Only an insert's reject takes its words, and their link,
  // out of the document (`docs/marks.go`'s `applySuggestion`, `docs/reject.go`'s
  // `rejectedInsert`); a replace's leaves the document as it was. The page writes no insert, which
  // only an editor in suggestion mode writes around the words it typed, so the spec holds the
  // words and the test hook marks them as one (`api.ts`'s `markInsertSuggestion`). Making the
  // issue cites the large issue from its spec, and the reject's settlement moves the rows the
  // spec's blocks carry, so neither step names an arm.
  "reject-suggestion": {
    prepare: async ({ page, pageKind, tag }) => {
      const words = `these words cite ${CITATION}`;
      const host = await awaitedIssue(tag, { spec: `Awaited save ${tag}: ${words}.\n` });
      const markId = `insert-${tag}`;
      await markInsertSuggestion(primaryDocument(host), markId, words);
      const suggestion = await createComment(host.key, {
        anchor: { artifact: "spec", mark_id: markId },
        body: `Awaited save ${tag} suggests a citation.`,
        suggestion: { replace_with: words },
      });
      const prepared = await suggestionDecision(page, pageKind, host.key, suggestion.id, {
        today: "Reject suggestion",
        new: CONTROL_LABELS.reject,
      });
      return { ...prepared, setup: { alone: false, arms: {} } };
    },
  },

  // A decision of an issue of the run's own, changed by a comment that cites the large issue.
  // The decision is a `decision` block in the `## Decisions` part of the issue's spec, which an
  // agent writes over the agent bearer, as `decision-records.e2e.ts`'s `decisionsPart` does; the
  // spec's statement and that part are the corpus document `awaited-save-decision.md`, split where
  // the part opens and each written into the run (`inRun`). Its `decided_by` names a session, so
  // the server's decisions read answers it waiting for review, and its `shaped` names the spec's
  // one statement, which its words name too, so the new page's review list holds it as well
  // (`decision-review.ts`'s `inReviewList`). Alice, the issue's assignee, reads both pages.
  // Today's act is the Decisions tab's Change
  // (`decision-records.e2e.ts`'s "Waiting for your review", `Change <decision>` form and Send
  // change), the new page's the Change on the decision's row in the Decisions view, whose node is
  // the spec's block (`blockNodeId`; `issue-page-q.e2e.ts`'s `data-row-action="change"`, "Your
  // change" and Send change, `DecisionActions.tsx`'s `ChangeComposer`). The saved result is the
  // change drawn: today's form closed, the new row asking for its change with no Keep and no
  // Change left.
  "change-decision-by-comment": {
    prepare: async ({ page, pageKind, tag }) => {
      const heading = `Awaited save ${tag}`;
      const shape = fixture("awaited-save-decision").markdown;
      const decisionsAt = shape.indexOf("\n## Decisions\n");
      if (decisionsAt === -1) {
        throw new Error("setup: awaited-save-decision.md holds no ## Decisions part");
      }
      const host = await awaitedIssue(tag, {
        assignee: "alice",
        spec: inRun(shape.slice(0, decisionsAt), tag),
      });
      const spec = primaryDocument(host);
      // The corpus document's decision block.
      const decisionBlock = "d1";
      await editArtifact(
        spec,
        {
          ops: [
            {
              after: "end",
              markdown: inRun(shape.slice(decisionsAt + 1), tag, host.key),
              op: "insert",
            },
          ],
        },
        { as: "agent" }
      );
      const words = `${heading} asks for a change that cites ${CITATION}.`;
      if (pageKind === "today") {
        await loadIssue(page, "today", host.key, "decisions");
        await page
          .getByRole("region", { name: "Waiting for your review" })
          .getByRole("button", { exact: true, name: "Change" })
          .click();
        const composer = page.getByRole("form", { name: `Change ${heading}` });
        await composer.getByRole("textbox").fill(words);
        return {
          drawn: () => expect(composer).toBeHidden(),
          drawnWhen: {
            name: `the form Change ${heading} hidden`,
            parts: [toBeHidden(byRole("form", { has: `Change ${heading}` }))],
          },
          moves: COMMENT_CITATION,
          save: () => composer.getByRole("button", { name: "Send change" }).click(),
          setup: NOTHING,
        };
      }
      const decision = blockNodeId((await getArtifact(spec)).slug, decisionBlock);
      await openPreset(page, host.key, "decisions");
      const row = nodeRow(page, decision).first();
      await row.locator('button[data-row-action="change"]').click();
      await row.getByLabel(CONTROL_LABELS.your_change).fill(words);
      return {
        drawn: () => expect(row.locator("button[data-row-action]")).toHaveCount(0),
        drawnWhen: {
          name: "the decision's row offers no Keep and no Change",
          parts: [
            toHaveCount(
              byCss("button[data-row-action]", {
                within: { ...nodeRowTarget(decision), first: true },
              }),
              0
            ),
          ],
        },
        moves: COMMENT_CITATION,
        save: () =>
          row.getByRole("button", { exact: true, name: CONTROL_LABELS.send_change }).click(),
        setup: NOTHING,
      };
    },
  },

  // An agent's approval request of the spec of an issue of the run's own, which waits on its
  // assignee, sent back from the header's Request changes with a reason that cites the large
  // issue: today's header (`approval.e2e.ts`'s header rows), the new page's (`issue-page-p.e2e.ts`'s
  // Request changes and its "Changes requested", `ApprovalChip.tsx`). The review answers the
  // request's ask with the reason, which is one more link of the ask's parts. On the new page the
  // dialog closes only once the reads the review makes stale have landed, so the page's own clock
  // holds it there to three limits too (`requestChangesClock`).
  "request-changes-approval": {
    prepare: async ({ page, pageKind, tag }) => {
      const host = await awaitedIssue(tag, {
        assignee: "alice",
        spec: `Awaited save ${tag}: the plan to review.\n`,
      });
      await requestApproval(primaryDocument(host), {}, ASKER);
      await loadIssue(page, pageKind, host.key);
      const header = pageKind === "today" ? page.getByTestId("issue-header") : issueHeader(page);
      const headerTarget = pageKind === "today" ? byTestId("issue-header") : NEW_HEADER;
      if (pageKind === "new") await expectHeaderDrawn(page);
      await header.getByRole("button", { exact: true, name: "Request changes" }).click();
      const dialog = page.getByRole("dialog", { name: "Request changes" });
      await dialog.getByLabel("Reason").fill(`Awaited save ${tag} needs ${CITATION} first.`);
      return {
        drawn: async () => {
          await expect(dialog).toHaveCount(0);
          await expect(header.getByRole("button", { name: "Changes requested" })).toBeVisible();
        },
        drawnWhen: {
          name: "the Request changes dialog gone, and Changes requested shown in the header",
          parts: [
            toHaveCount(byRole("dialog", { has: "Request changes" }), 0),
            toBeVisible(byRole("button", { has: "Changes requested" }, { within: headerTarget })),
          ],
        },
        moves: { alone: true, arms: { ask_block_links: 1 } },
        ...(pageKind === "new" ? { pageClock: requestChangesClock(page) } : {}),
        save: () => dialog.getByRole("button", { exact: true, name: "Request changes" }).click(),
        setup: NOTHING,
      };
    },
  },
};

/** What `requestChangesClock`'s recorder holds in the page, by the page's `performance.now()`. */
interface RequestChangesRecord {
  /** The click on the dialog's submit, by the click event's own `timeStamp`, the stamp the drawn
   *  watch takes of every act's input (`CLICK_STAMP`). */
  click: number | null;
  /** The moment no Request changes dialog is left on the page. */
  closed: number | null;
  /** The first moment the dialog shows it took the act. */
  sign: number | null;
}

interface RequestChangesClockWindow extends Window {
  __dispatchRequestChangesClock?: {
    readonly record: RequestChangesRecord;
    readonly stop: () => void;
  };
}

/** One API request among the page's resource entries, on the page's clock. */
interface ApiEntry {
  readonly end: number;
  readonly path: string;
  readonly start: number;
}

/**
 * The page clock of the new page's Request changes, whose dialog closes only once the reads its
 * review makes stale have landed (`ApprovalChip.tsx`'s `onSuccess` returns them), and which is
 * held to the three limits that span them (`READ_LIMITS`). A recorder in the page stamps, on the
 * clock of `performance.now()`: the click on the dialog's submit, by a capturing listener on
 * `document`, which runs before React's own listener on its root, at the click event's own
 * `timeStamp`, as the drawn watch stamps every act's input; the first moment the dialog shows it
 * took the act while its write is out, its Reason box read-only and its Cancel reading Close
 * (`RequestChangesDialog`); and the moment the dialog leaves the page. The API's requests are the
 * page's resource entries, on the same clock. The act's own time is the drawn watch's.
 */
function requestChangesClock(page: Page): PageClock {
  return {
    install: () =>
      page.evaluate(
        ({ close }) => {
          const named = '[role="dialog"][aria-label="Request changes"]';
          const dialog = document.querySelector(named);
          if (dialog === null) throw new Error("no Request changes dialog is open to time");
          const record: RequestChangesRecord = { click: null, closed: null, sign: null };
          const signed = () => {
            const reason = dialog.querySelector('textarea[aria-label="Reason"]');
            return (
              reason instanceof HTMLTextAreaElement &&
              reason.readOnly &&
              [...dialog.querySelectorAll("button")].some(
                (button) => button.textContent?.trim() === close
              )
            );
          };
          const onClick = (event: MouseEvent) => {
            const button = event.target instanceof Element ? event.target.closest("button") : null;
            if (
              record.click === null &&
              button !== null &&
              dialog.contains(button) &&
              button.textContent?.trim() === "Request changes"
            ) {
              record.click = event.timeStamp;
            }
          };
          const sign = new MutationObserver(() => {
            if (record.sign === null && signed()) {
              record.sign = performance.now();
              sign.disconnect();
            }
          });
          const gone = new MutationObserver(() => {
            if (!dialog.isConnected && document.querySelector(named) === null) {
              record.closed = performance.now();
              gone.disconnect();
            }
          });
          // A page's buffer of resource entries holds 250 by default, which its load can fill,
          // and a full buffer drops the act's entries.
          performance.setResourceTimingBufferSize(100_000);
          if (signed()) {
            record.sign = performance.now();
          } else {
            sign.observe(dialog, {
              attributeFilter: ["readonly"],
              attributes: true,
              characterData: true,
              childList: true,
              subtree: true,
            });
          }
          gone.observe(document.body, { childList: true, subtree: true });
          document.addEventListener("click", onClick, { capture: true });
          (window as RequestChangesClockWindow).__dispatchRequestChangesClock = {
            record,
            stop: () => {
              document.removeEventListener("click", onClick, { capture: true });
              sign.disconnect();
              gone.disconnect();
            },
          };
        },
        { close: CONTROL_LABELS.close }
      ),
    read: async () => {
      const { api, record } = await page.evaluate(() => {
        const clock = (window as RequestChangesClockWindow).__dispatchRequestChangesClock;
        if (clock === undefined) throw new Error("the page holds no Request changes recorder");
        clock.stop();
        const resources = performance.getEntriesByType("resource") as PerformanceResourceTiming[];
        const entries: ApiEntry[] = [];
        for (const entry of resources) {
          const path = new URL(entry.name).pathname;
          if (path.startsWith("/api/")) {
            entries.push({ end: entry.responseEnd, path, start: entry.startTime });
          }
        }
        return { api: entries, record: clock.record };
      });
      return requestChangesTimes(api, record);
    },
  };
}

/** The three limits of the new page's Request changes from what its recorder read
 *  (`requestChangesClock`). The save is the first entry under `/reviews` sent after the click, the
 *  review's POST: an entry names no method, and a read of the reviews goes after the save's
 *  answer. The re-reads are the API requests sent after the save's answer: the first of them sent
 *  is the re-read the page sends, and the last answer among those sent before the dialog closed is
 *  the read the drawn result waits on. */
function requestChangesTimes(
  api: readonly ApiEntry[],
  { click, closed, sign }: RequestChangesRecord
): PageClockTimes {
  const missing: Partial<Record<PageClockKey, string>> = {};
  /** `to - from`, each end with why the record may lack it; where it lacks either, null, with
   *  the first lacking end's why under `key`. */
  const span = (
    key: PageClockKey,
    [from, noFrom]: readonly [number | null, string],
    [to, noTo]: readonly [number | null, string]
  ): number | null => {
    if (from === null || to === null) {
      missing[key] = from === null ? noFrom : noTo;
      return null;
    }
    return to - from;
  };
  const noClick = "no click on the dialog's submit was recorded";
  const noClosed = "the dialog leaving the page was not recorded";
  const save: ApiEntry | undefined =
    click === null
      ? undefined
      : api
          .filter((entry) => entry.start >= click && entry.path.endsWith("/reviews"))
          .sort((a, b) => a.start - b.start)[0];
  const noSave = click === null ? noClick : "no POST .../reviews entry was sent after the click";
  const reads = save === undefined ? [] : api.filter((entry) => entry.start >= save.end);
  const firstRead: ApiEntry | undefined = [...reads].sort((a, b) => a.start - b.start)[0];
  const lastRead: ApiEntry | undefined =
    closed === null
      ? undefined
      : reads.filter((entry) => entry.start < closed).sort((a, b) => b.end - a.end)[0];
  let noLastRead = "no API request was sent after the save's answer and before the dialog closed";
  if (save === undefined) noLastRead = noSave;
  else if (closed === null) noLastRead = noClosed;
  return {
    limits: {
      drawn_after_read_ms: span(
        "drawn_after_read_ms",
        [lastRead?.end ?? null, noLastRead],
        [closed, noClosed]
      ),
      read_sent_ms: span(
        "read_sent_ms",
        [save?.end ?? null, noSave],
        [firstRead?.start ?? null, "no API request was sent after the save's answer"]
      ),
      sign_ms: span(
        "sign_ms",
        [click, noClick],
        [sign, "the dialog never showed it took the act: Reason read-only and Cancel reading Close"]
      ),
    },
    missing,
  };
}

/** Makes an issue of the run's own whose spec holds words a suggestion replaces with words that
 *  cite the large issue (`threads.e2e.ts`'s anchored suggestions), and sets the run to decide it
 *  with the control `names` gives for the page (`suggestionDecision`). */
async function decideSuggestion(
  page: Page,
  pageKind: IssuePageKind,
  tag: string,
  names: { readonly new: string; readonly today: string }
): Promise<PreparedAct> {
  const host = await awaitedIssue(tag, {
    spec: `Awaited save ${tag}: these words are replaced.\n`,
  });
  const suggestion = await createComment(host.key, {
    anchor: { artifact: "spec", quote: "these words are replaced" },
    body: `Awaited save ${tag} suggests a citation.`,
    suggestion: { replace_with: `these words cite ${CITATION}` },
  });
  return suggestionDecision(page, pageKind, host.key, suggestion.id, names);
}

/** Loads the Conversation of `key`, which holds the suggestion `suggestionId`, and sets the run to
 *  decide it with the control `names` gives for the page: on today's page the suggestion's
 *  Conversation card's, on the new page Details' facts of its row. The saved result is the
 *  suggestion drawn decided, with neither decision offered any more. */
async function suggestionDecision(
  page: Page,
  pageKind: IssuePageKind,
  key: string,
  suggestionId: string,
  names: { readonly new: string; readonly today: string }
): Promise<PreparedAct> {
  await loadIssue(page, pageKind, key);
  const turnCss = `[data-turn=${cssString(`comment:${suggestionId}`)}]`;
  const control =
    pageKind === "today"
      ? page
          .locator(turnCss)
          .getByTestId(`margin-comment-${suggestionId}`)
          .getByRole("button", { name: names.today })
      : (await focusedRowFacts(page, suggestionId)).getByRole("button", {
          exact: true,
          name: names.new,
        });
  await expect(control).toBeVisible();
  const drawnWhen: DrawnWhen =
    pageKind === "today"
      ? {
          name: `${names.today} gone from the suggestion's card`,
          parts: [
            toHaveCount(
              byRole(
                "button",
                { has: names.today },
                {
                  within: byTestId(`margin-comment-${suggestionId}`, { within: byCss(turnCss) }),
                }
              ),
              0
            ),
          ],
        }
      : {
          // `issue-page-m.ts`'s `focusedRowFacts` reads the facts in `issue-page.ts`'s
          // `marginShell`.
          name: `${names.new} gone from the focused row's facts in Details`,
          parts: [
            toHaveCount(
              byRole(
                "button",
                { exact: names.new },
                {
                  within: byTestId("focused-node-facts", {
                    within: byTestId("desktop-margin-shell"),
                  }),
                }
              ),
              0
            ),
          ],
        };
  return {
    drawn: () => expect(control).toHaveCount(0),
    drawnWhen,
    moves: { alone: false, arms: {} },
    save: () => control.click(),
    setup: NOTHING,
  };
}

/**
 * Closing a small corpus issue with Unlink them for the one open child a run gives it, which its
 * count's children arm holds: today's from its header's Close issue and the rule's question
 * (`parent-status-choice.e2e.ts`), the new page's from its header's actions menu
 * (`IssueHeader.tsx`'s Close issue) and the same question (`IssueStatusNotes.tsx`'s
 * `ParentStatusDialog`). Unlink them unlinks every open child, so any open child it holds is
 * closed once before the first run, and each run's close is undone after it; both are put back
 * after the last run. Not on the large issue: main's status move of it takes more than 200 ms at
 * the server by itself (`PreparedAct.target`). The large issue's arms move with neither step.
 */
function statusMoveAct(): AwaitedAct {
  let parent = "";
  let status = "";
  const reopen = async () => {
    if ((await getIssue(parent)).status !== status) {
      await patchIssue(parent, { status });
    }
  };
  return {
    beforeRuns: async () => {
      parent = await smallCorpusIssue();
      status = (await getIssue(parent)).status;
      const open = (await listIssues(AWAITED_PROJECT)).filter(
        (issue) => issue.parent === parent && issue.status !== "done"
      );
      for (const child of open) await patchIssue(child.key, { status: "done" });
      return async () => {
        await reopen();
        for (const child of open) await patchIssue(child.key, { status: child.status });
      };
    },
    prepare: async ({ page, pageKind, tag }) => {
      const child = await createIssue({
        force: true,
        parent,
        project: AWAITED_PROJECT,
        title: `Awaited save ${tag}`,
      });
      const question = page.getByRole("dialog", {
        name: `Move ${parent} to ${statusText("done")}?`,
      });
      let childDrawn: Locator;
      let closed: Locator;
      let drawnWhen: DrawnWhen;
      if (pageKind === "today") {
        await loadIssue(page, "today", parent, "children");
        const header = page.getByTestId("issue-header");
        childDrawn = page
          .locator("#issue-children-panel")
          .getByRole("link", { name: `${child.key} · ${child.title}` });
        closed = header.getByRole("button", { exact: true, name: "Reopen issue" });
        await expect(childDrawn).toBeVisible();
        drawnWhen = {
          name: `Reopen issue shown in the header, and ${child.key}'s link gone from the Children tab`,
          parts: [
            toBeVisible(
              byRole("button", { exact: "Reopen issue" }, { within: byTestId("issue-header") })
            ),
            toHaveCount(
              byRole(
                "link",
                { has: `${child.key} · ${child.title}` },
                { within: byCss("#issue-children-panel") }
              ),
              0
            ),
          ],
        };
        await header.getByRole("button", { exact: true, name: "Close issue" }).click();
      } else {
        await loadIssue(page, "new", parent);
        await expectHeaderDrawn(page);
        childDrawn = childRow(page, child.key);
        closed = issueHeader(page).getByText(STATE_LINES.closed, { exact: true });
        await expect(childDrawn.first()).toBeVisible();
        drawnWhen = {
          name: `the header's line "${STATE_LINES.closed}" shown, and ${child.key}'s row gone from the outline`,
          parts: [
            // `getByText`'s exact text, which `IssueHeader.tsx` draws as a `p`.
            toBeVisible(byCss("p", { text: { exact: STATE_LINES.closed }, within: NEW_HEADER })),
            toHaveCount(
              byCss(`${NODE_SELECTORS.nodeRow}[data-node-id=${cssString(child.key)}]`, {
                within: OUTLINE,
              }),
              0
            ),
          ],
        };
        // The new page's Status offers no Done: its header's actions menu closes an issue
        // (`IssueHeader.tsx`'s close action, `issue-page-p.e2e.ts`'s actions menu).
        const header = issueHeader(page);
        await header
          .getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions })
          .click();
        await header.getByRole("button", { exact: true, name: CONTROL_LABELS.close_issue }).click();
      }
      // Each choice waits for its own dry run, so the timed press is not the wait for it.
      const unlink = question.getByRole("button", { exact: true, name: "Unlink them" });
      await expect(unlink).toBeEnabled();
      return {
        after: reopen,
        drawn: async () => {
          await expect(closed).toBeVisible();
          await expect(childDrawn).toHaveCount(0);
        },
        drawnWhen,
        moves: NOTHING,
        save: () => unlink.click(),
        setup: NOTHING,
        target: parent,
      };
    },
  };
}

/** Fails, naming the run `run`, at once where its page clock lacks one of its three limits
 *  (`READ_LIMITS`): on every run of either side, since a run whose limits the clock could not
 *  read measured nothing it is held to. */
function requireClockValues(run: string, { missing }: PageClockTimes): void {
  const lacking = Object.entries(missing);
  if (lacking.length > 0) {
    throw new Error(
      `${run}: ${lacking.map(([key, why]) => `${key} cannot be computed: ${why}`).join("; ")}`
    );
  }
}

/** Fails, naming the run `run`, at the case's end where its page clock holds one of its three
 *  limits above 200 ms (`READ_LIMITS`), so that every run is measured and printed first. */
function expectReadLimits(run: string, { limits }: PageClockTimes): void {
  for (const [key, spans] of Object.entries(READ_LIMITS) as [keyof typeof READ_LIMITS, string][]) {
    const ms = limits[key] ?? Number.NaN;
    expect
      .soft(ms, `${run}: the limit ${key}, ${spans}, took ${ms.toFixed(1)} ms, want <= 200 ms`)
      .toBeLessThanOrEqual(200);
  }
}

/** Waits until the head's backlink count work is quiet (`COUNT_WORK_SQL` reads 0), reading it every
 *  25 ms for up to 30 s, and answers how long the wait took, in ms. `main` has no such tables. */
async function countWorkQuiet(step: string): Promise<number> {
  const started = performance.now();
  for (;;) {
    const read = await sql(COUNT_WORK_SQL);
    if (read === "0") return performance.now() - started;
    if (performance.now() - started >= 30_000) {
      throw new Error(
        `${step}: the backlink count work was not quiet within 30 s: the last read of the work left read ${read}`
      );
    }
    // The server does its count work in the background and nothing announces its end, so the
    // work left is read again after a short pause.
    await sleep(25);
  }
}

/** Whether each head run reads what its save's mark functions spent (`DISPATCH_E2E_MARK_STATS=1`,
 *  on the head only, since `main` has no such functions): their calls and own time, which the
 *  run's line prints beside its writes' `db_ms`. The Job turns `track_functions` on for the head's
 *  database itself; without it, Postgres counts no function. */
const AWAITED_MARK_STATS = process.env.DISPATCH_E2E_MARK_STATS === "1" && !AWAITED_ON_MAIN;

/** How long a read of the function counts waits first: a backend keeps its function counts until
 *  it flushes them into the shared statistics, at a transaction's end 1 s or more after its last
 *  flush and otherwise after 10 s idle (PostgreSQL 15 and later, `PGSTAT_MIN_INTERVAL` and
 *  `PGSTAT_IDLE_INTERVAL`), so a read is whole only once every backend has idled past 10 s. */
const MARK_STATS_FLUSH_MS = 11_000;

/** The calls and own time in ms (`self_time`) of each mark function the shared statistics count,
 *  as one JSON object keyed by the function's signature, since two functions share the name
 *  `backlink_mark_issues` and a key by name alone would keep one of them. */
const MARK_STATS_SQL = `select coalesce(json_object_agg(funcid::regprocedure::text, json_build_array(calls, self_time)), '{}')
  from pg_stat_user_functions where funcname like 'backlink\\_mark\\_%'`;

/** One read of `MARK_STATS_SQL`: each mark function's calls and own time in ms so far. */
type MarkStats = Readonly<Record<string, readonly [calls: number, selfMs: number]>>;

/** Reads `MARK_STATS_SQL` once every backend has flushed the function counts it held. */
async function flushedMarkStats(): Promise<MarkStats> {
  // Nothing announces a backend's flush of its function counts, so the read waits out the 10 s
  // idle flush of a backend that ran a mark function less than 1 s after its last flush.
  await sleep(MARK_STATS_FLUSH_MS);
  return JSON.parse(await sql(MARK_STATS_SQL)) as MarkStats;
}

/** How long the read before a save waits for the mark functions to fall quiet. */
const MARK_STATS_QUIET_MS = 5 * 60_000;

/** Reads `MARK_STATS_SQL` once no mark function has run for a whole flush interval: two flushed
 *  reads in a row that are equal. The server's own duties write counted relations after earlier
 *  writes (the reference excerpts' reconciliation updates `refs` in batches, and each update
 *  statement calls `backlink_mark_refs`), and a read taken while they run would charge their
 *  calls to the next save. */
async function quietMarkStats(step: string): Promise<MarkStats> {
  const started = performance.now();
  let before = await flushedMarkStats();
  for (;;) {
    const after = await flushedMarkStats();
    const spent = marksSpent(before, after);
    if (spent.calls === 0) return after;
    if (performance.now() - started >= MARK_STATS_QUIET_MS) {
      throw new Error(
        `${step}: the mark functions did not fall quiet within ${MARK_STATS_QUIET_MS / 60_000} min: ${JSON.stringify(spent)} in the last ${MARK_STATS_FLUSH_MS / 1000} s`
      );
    }
    before = after;
  }
}

/** `ms` rounded to 0.01 ms, as an awaited run's line prints each time it holds; null stays null. */
function hundredths(ms: number): number;
function hundredths(ms: number | null): number | null;
function hundredths(ms: number | null): number | null {
  return ms === null ? null : Math.round(ms * 100) / 100;
}

/** Summary of what the mark functions spent between two reads (`marksSpent`). */
interface MarksSpent {
  readonly by_function: Record<string, [calls: number, selfMs: number]>;
  readonly calls: number;
  readonly self_ms: number;
}

/** What the mark functions spent from the read `before` to the read `after`: the calls and own
 *  time in ms of them all, and of each function whose counts changed, each time rounded to
 *  0.01 ms. */
function marksSpent(before: MarkStats, after: MarkStats): MarksSpent {
  const byFunction: Record<string, [calls: number, selfMs: number]> = {};
  let calls = 0;
  let selfMs = 0;
  for (const name of new Set([...Object.keys(before), ...Object.keys(after)])) {
    const [callsBefore, msBefore] = before[name] ?? [0, 0];
    const [callsAfter, msAfter] = after[name] ?? [0, 0];
    if (callsAfter === callsBefore && msAfter === msBefore) continue;
    byFunction[name] = [callsAfter - callsBefore, hundredths(msAfter - msBefore)];
    calls += callsAfter - callsBefore;
    selfMs += msAfter - msBefore;
  }
  return { by_function: byFunction, calls, self_ms: hundredths(selfMs) };
}

// SLOW(>=2s): ten runs (in turns, the runs the schedule gives the side), each making what its act
// needs, loading the page over the corpus's large issues and reading the corpus by psql around the
// act, with every corpus issue checked before each run after the first.
// On main (DISPATCH_E2E_CORPUS_MAIN=1) the corpus holds no stored count, so the cases hold no count
// state of it, as the timing case does on main.
test.describe("awaited saves", () => {
  test.use({ corpusCountState: AWAITED_ON_MAIN ? "any" : "stored" });

  for (const { page: pageKind, row } of awaitedSaveCases(AWAITED_SAVE_ROWS)) {
    test(`AwaitedSave/${pageKind}/${row.act} @corpus @phone`, async ({
      corpus,
      page,
    }, testInfo) => {
      // With DISPATCH_E2E_TURNS the case takes turns with the other side's (`awaited-turns.ts`).
      const turns = turnsFromEnvironment();
      test.setTimeout(turns === undefined ? 600_000 : TURNS_TEST_TIMEOUT_MS);
      let restore: (() => Promise<void>) | undefined;
      try {
        // Count the live socket's notices inside each timed window (R6): today's page may read
        // its issue once more for each notice.
        const liveSockets = watchLiveSockets(page);
        // What the page has in flight, from before it loads anything, so an act's `after` can wait
        // for the page to go quiet (`removeUpload`).
        const traffic = { quietFor: watchInFlight(page) };
        const width = await assertProjectViewport(page, testInfo);
        const act = AWAITED_ACTS[row.id];
        if (act === undefined) throw new Error(`no act drives the awaited-save row "${row.id}"`);
        if (pageKind === "new") await withIssuePage(page.context(), "alice");
        // Today's request window (Verification v39) ends no earlier than the event feed's 100 ms
        // batch flush after the act (v38's end): observe that flush on every document load of
        // today's page, identically on both `main`'s and the head's untouched web bundles.
        if (pageKind === "today") await installEventFeedFlushWatcher(page);

        const beforeRuns = await largeIssueArms();
        restore = await act.beforeRuns?.();
        await recordMoves(corpus, `${row.act}'s preparation`, beforeRuns, NOTHING);
        // The head's count work for the preparation, and any fill or sweep its server started,
        // ends before the first turn, so none of it runs under main's runs.
        if (!AWAITED_ON_MAIN) await countWorkQuiet(`${row.act}'s preparation`);
        await turns?.ready();
        const runs = turns?.runs ?? soloRuns(AWAITED_SAVE_RUNS);
        for (const scheduled of runs) {
          const { run } = scheduled;
          const name = `AwaitedSave/${pageKind}/${row.act} run ${run} (${width}px)`;
          await turns?.take(scheduled);
          if (run > 1) {
            await corpus.verify();
          }
          const tag = `${row.id}-${pageKind}-${width}-run-${String(run).padStart(2, "0")}`;
          const atStart = await largeIssueArms();
          const prepared = await act.prepare({
            liveSockets,
            page,
            pageKind,
            phone: width === 390,
            tag,
            traffic,
          });
          const before = await recordMoves(corpus, `run ${run}'s setup`, atStart, prepared.setup);
          const target = prepared.target ?? PRIMARY_ISSUE;
          const beforeQ = await corpus.queryQNull(target);
          // Every untimed wait of the run comes here, before `ready`, whose steps are the act's
          // last before the measurement's setup and its input, so no wait gives the server time to
          // settle by itself what `ready` wrote (`PreparedAct.ready`, `changedBySave`). A mark the
          // preparation wrote is counted before the click, so its count work is not timed with the
          // save.
          const quietBeforeMs = AWAITED_ON_MAIN
            ? null
            : await countWorkQuiet(`${name} before the click`);
          // Sample the mark functions' counts before the save, once they fall quiet. Warm-up runs
          // skip this sampling but still check that the save completed and produced measurements.
          const marksBefore =
            AWAITED_MARK_STATS && scheduled.set !== "warm"
              ? await quietMarkStats(`${name} before the click`)
              : null;
          let preparationQuiet: PreparationQuiet | undefined;
          if (pageKind === "today") {
            // Both servers' pages reach the act's last steps, and its click, with the refresh
            // scheduler in the same state: a second past the preparation's last fetch, so the
            // flush defers no read on one side that it sends at once on the other.
            preparationQuiet = await awaitPreparationQuiet(page);
          }
          await prepared.ready?.();
          // The new page's Request changes is held to three limits read in the page's own clock
          // (`PageClock`), whose recorder starts here, untimed.
          await prepared.pageClock?.install();

          // The API requests the page sends inside the request window, each with when it was sent
          // and how long its answer took, so a slow run names what it waited for. For today's
          // page (Verification v39), the request window stays open past the drawn result until the
          // later of two points: the event feed's 100 ms batch carrying the act's last event has
          // flushed and every `/api/` read it started has answered (v38's end), and 2,000 ms after
          // the click (`REQUEST_WINDOW_FLOOR_MS`). The watchers stay on for the trace past the
          // window's end, whose requests the record names (`after_requests`) and the run does not
          // count.
          const sent: WindowApiRequest[] = [];
          const inFlight = new Set<Request>();
          const finishedAt = new Map<Request, number>();
          const onRequest = (request: Request) => {
            if (new URL(request.url()).pathname.startsWith("/api/")) {
              sent.push({ at: performance.now(), request });
              inFlight.add(request);
            }
          };
          const onRequestSettled = (request: Request) => {
            if (inFlight.delete(request)) {
              finishedAt.set(request, performance.now());
            }
          };
          const detachRequestWatchers = () => {
            page.off("request", onRequest);
            page.off("requestfinished", onRequestSettled);
            page.off("requestfailed", onRequestSettled);
          };
          let beforeEventId = 0n;
          if (pageKind === "today") {
            beforeEventId = BigInt((await sql("select coalesce(max(id), 0) from events")).trim());
          }
          page.on("request", onRequest);
          page.on("requestfinished", onRequestSettled);
          page.on("requestfailed", onRequestSettled);
          const logOffset = serverLogOffset();
          const noticesFrom = liveSockets.received.length;
          let noticesTo = noticesFrom;
          let stamps: DrawnStamps;
          let playwrightMs = 0;
          let clock: PageClockTimes | undefined;
          let taken: readonly AccessLine[] = [];
          let saveMs = 0;
          let marks: MarksSpent | null = null;
          let requestWindow: RequestWindowRecord | undefined;
          // The page's own watch of the act's drawn result, installed untimed as the last step
          // before the timed span (`drawn-watch.ts`).
          const watch = await watchDrawn(page, name, prepared.drawnWhen);
          // Today's flush is measured on the page's own clock from the click: the browser's
          // monotonic clock, sampled as the install's last step and so right before `started`.
          const clickPageNow = pageKind === "today" ? watch.installedAt : 0;
          const started = performance.now();
          try {
            await prepared.save();
            // The act's time, for every act on both pages and both servers: from its input
            // event's own `timeStamp` to the frame that draws its result, both stamped by the
            // page's own clock, and read with no poll.
            stamps = await watch.read();
            // The act's own locator expects, which resolve at once now, and then the watch's
            // condition once more, so a condition that drifted from them fails the run. Node's
            // time to them is recorded (`playwright_ms`) and decides nothing.
            await prepared.drawn();
            playwrightMs = performance.now() - started;
            await watch.agree();
            if (pageKind !== "today") {
              noticesTo = liveSockets.received.length;
              detachRequestWatchers();
            }
            clock = await prepared.pageClock?.read();
            // The save's time is its writes' time at the server: each write the window sent, read
            // from the server's own line of it.
            const writes = sent
              .map(({ request }) => ({
                method: request.method(),
                path: new URL(request.url()).pathname,
              }))
              .filter(({ method }) => !["GET", "HEAD", "OPTIONS"].includes(method));
            if (writes.length === 0) {
              const sentNow = sent.map((entry) => {
                const took = entry.request.timing().responseEnd;
                return `${windowRequestLine(entry, started)} ${took < 0 ? "unanswered" : `${Math.round(took)}ms`}`;
              });
              throw new Error(
                `${name}: the timed window sent no write, though every awaited act saves; it sent ${sentNow.length === 0 ? "no API request" : sentNow.join(", ")}`
              );
            }
            const access = await awaitAccessLines(logOffset, writes);
            taken = access.taken;
            saveMs = taken.reduce((sum, line) => sum + line.elapsedMs, 0);
            // Read the act's last event right after the save's HTTP write commits, so a later
            // unrelated event cannot move the target id.
            const actLastEventId =
              pageKind === "today"
                ? BigInt((await sql("select coalesce(max(id), 0) from events")).trim())
                : 0n;
            // Today's request window closes here, before the mark functions' 11 s statistics
            // wait below, so that wait adds no request to the head's window that main's lacks.
            // The live socket's notices are counted to the window's end, not through the trace
            // past it.
            if (pageKind === "today") {
              requestWindow = await awaitEventFeedFlush({
                actLastEventId,
                beforeEventId,
                clickPageNow,
                finishedAt,
                inFlight,
                onWindowEnd: () => {
                  noticesTo = liveSockets.received.length;
                },
                page,
                sent,
                started,
              });
              detachRequestWatchers();
            }
            // The mark functions' counts after the save, read before the Q(NULL) poll, the moves'
            // record and `after()`, which write too, so what they spent is the save's and what the
            // server did for it in the wait.
            marks = marksBefore === null ? null : marksSpent(marksBefore, await flushedMarkStats());
          } finally {
            detachRequestWatchers();
          }
          const elapsedMs = stamps.drawn_at - stamps.input_at;
          // Today's run counts the requests that start by its window's end: the watchers stayed
          // on through the trace past it, whose requests the record names apart.
          const windowEndMs = requestWindow?.window_end_ms;
          const requests = sent
            .filter(({ at }) => windowEndMs === undefined || at - started <= windowEndMs)
            .map((entry) => {
              const took = entry.request.timing().responseEnd;
              return `${windowRequestLine(entry, started)} ${took < 0 ? "unanswered" : `${Math.round(took)}ms`}`;
            });
          // A count Dispatch derives after the write's answer, as a document's settlement does, is
          // read until it lands.
          await expect
            .poll(() => corpus.queryQNull(target), {
              message: `AwaitedSave/${pageKind}/${row.act} run ${run} must change Q(NULL) of ${target}`,
              timeout: 30_000,
            })
            .not.toBe(beforeQ);
          const afterQ = await corpus.queryQNull(target);
          await prepared.changedBySave?.();
          const acted = await recordMoves(corpus, `run ${run}'s act`, before, prepared.moves);
          await prepared.after?.();
          if (prepared.afterMoves !== undefined) {
            await recordMoves(corpus, `run ${run}'s after`, acted, prepared.afterMoves);
          }
          // The turn passes once the head's count work for this run is done, so none of it slows
          // the other side's save.
          if (!AWAITED_ON_MAIN) await countWorkQuiet(`${name} after the run`);
          turns?.pass(scheduled);

          console.log(
            JSON.stringify({
              act: row.act,
              after_q: afterQ,
              before_q: beforeQ,
              check: "c-page:awaited-save",
              elapsed_ms: hundredths(elapsedMs),
              issue: target,
              limits:
                clock === undefined
                  ? undefined
                  : Object.fromEntries(
                      Object.entries(clock.limits).map(([key, ms]) => [key, hundredths(ms)])
                    ),
              marks,
              notices: liveSockets.received
                .slice(noticesFrom, noticesTo)
                .filter((type) => type === "backlink_count").length,
              page: pageKind,
              page_clock: {
                changed_at: hundredths(stamps.changed_at),
                click_stamp: stamps.click_stamp,
                drawn: stamps.drawn,
                drawn_at: hundredths(stamps.drawn_at),
                input: stamps.input,
                input_at: hundredths(stamps.input_at),
              },
              page_issue: /^\/issues\/([^/]+)/.exec(new URL(page.url()).pathname)?.[1] ?? null,
              playwright_ms: hundredths(playwrightMs),
              preparation_quiet: preparationQuiet,
              quiet_before_ms: hundredths(quietBeforeMs),
              request_window: requestWindow,
              requests,
              run,
              save_ms: saveMs,
              save_writes: taken.map(
                (line) =>
                  `${line.method} ${line.path} ${line.elapsedMs}ms db=${line.dbMs}ms/${line.dbCalls}`
              ),
              server: AWAITED_ON_MAIN ? "main" : "head",
              set: scheduled.set,
              turn: scheduled.turn,
              width,
            })
          );
          if (clock !== undefined) requireClockValues(name, clock);
          // Warm-up runs skip the latency limits but still check that the save completed and
          // produced measurements. The Job compares main's saves with main's own times and
          // today's page with main's requests and click-to-draw time. R43's latency limits apply
          // only to timed runs on the new page (Verification v28).
          if (AWAITED_ON_MAIN || scheduled.set === "warm" || pageKind === "today") {
            continue;
          }
          // Soft, so every run is measured and printed before the case fails.
          if (clock === undefined) {
            expect
              .soft(
                elapsedMs,
                `${name} took ${elapsedMs.toFixed(1)} ms from its input to the frame that draws its result, want <= 200 ms`
              )
              .toBeLessThanOrEqual(200);
          } else {
            expectReadLimits(name, clock);
          }
        }
      } catch (error) {
        turns?.abort(error);
        throw error;
      } finally {
        await restore?.();
      }
    });
  }
});
