// Shared helpers for the `c-page` corpus browser checks (`e2e/backlink-count-pages.e2e.ts` and
// `e2e/backlink-count-awaited.e2e.ts`): viewport assertion, issue page loading, server access-log
// reading, count-box/first-shown inspection, count-work settling, and mark-function statistics.

import { closeSync, fstatSync, openSync, readSync, statSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";

import { baseUrl, userHeaders } from "./api";
import type { IssuePageKind } from "./awaited-saves";
import {
  CORPUS_ISSUES,
  COUNT_WORK_SQL,
  corpusHostOf,
  expect,
  type Page,
  type TestInfo,
} from "./corpus-test";
import { gotoIssue } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { sql } from "./psql";

export const PRIMARY_ISSUE = CORPUS_ISSUES[0] ?? "SHAPEA-1";
export const PRIMARY_HOST = corpusHostOf(PRIMARY_ISSUE);

/** Whether the run is against `main`'s server and web (`DISPATCH_E2E_CORPUS_MAIN=1`, which the
 *  timing case reads too): each act is then timed and printed as on head and held to no limit,
 *  since the Job holds each save's p90 at the server on head to its p90 on `main` itself. */
export const AWAITED_ON_MAIN = process.env.DISPATCH_E2E_CORPUS_MAIN === "1";

export interface LayoutShiftWindow extends Window {
  __dispatchCls?: number;
}

interface FirstShownWindow extends Window {
  __dispatchCountFirstShown?: Promise<string | null>;
}

/** Sets 1440x900 under `chromium` (whose Desktop Chrome default is 1280 px), leaves `iphone` at
 *  390 px, and fails if the active viewport width does not match the project's width. */
export async function assertProjectViewport(page: Page, testInfo: TestInfo): Promise<number> {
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
export async function openIssueOnPage(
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
export function issueListReads(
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
export interface AccessLine {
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
export interface LoggedRequest {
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
export function serverLogOffset(): number {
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
export async function awaitAccessLines(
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
export async function releaseBacklinkHold(): Promise<void> {
  const headers = await userHeaders("alice");
  const response = await fetch(`${baseUrl}/api/v1/_test/backlink-hold`, {
    headers,
    method: "DELETE",
  });
  expect(response.status, "DELETE /api/v1/_test/backlink-hold must answer 204").toBe(204);
}

/** Measures the bounding box of the count box inside today's header pill or the new margin. */
export async function countBoxRect(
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
export async function watchFirstShownCount(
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

/** Waits until the head's backlink count work is quiet (`COUNT_WORK_SQL` reads 0), reading it every
 *  25 ms for up to 30 s, and answers how long the wait took, in ms. `main` has no such tables. */
export async function countWorkQuiet(step: string): Promise<number> {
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
export const AWAITED_MARK_STATS = process.env.DISPATCH_E2E_MARK_STATS === "1" && !AWAITED_ON_MAIN;

/** How long a read of the function counts waits first: a backend keeps its function counts until
 *  it flushes them into the shared statistics, at a transaction's end 1 s or more after its last
 *  flush and otherwise after 10 s idle (PostgreSQL 15 and later, `PGSTAT_MIN_INTERVAL` and
 *  `PGSTAT_IDLE_INTERVAL`), so a read is whole only once every backend has idled past 10 s. */
const MARK_STATS_FLUSH_MS = 11_000;

/** The calls and own time in ms (`self_time`) of each mark function the shared statistics count,
 *  as one JSON object keyed by the function's signature, since two functions share the name
 *  `issue_backlink_mark_issues` and a key by name alone would keep one of them. */
const MARK_STATS_SQL = `select coalesce(json_object_agg(funcid::regprocedure::text, json_build_array(calls, self_time)), '{}')
  from pg_stat_user_functions where funcname like 'issue\\_backlink\\_mark\\_%'`;

/** One read of `MARK_STATS_SQL`: each mark function's calls and own time in ms so far. */
export type MarkStats = Readonly<Record<string, readonly [calls: number, selfMs: number]>>;

/** Reads `MARK_STATS_SQL` once every backend has flushed the function counts it held. */
export async function flushedMarkStats(): Promise<MarkStats> {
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
 *  statement calls `issue_backlink_mark_refs`), and a read taken while they run would charge their
 *  calls to the next save. */
export async function quietMarkStats(step: string): Promise<MarkStats> {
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
export function hundredths(ms: number): number;
export function hundredths(ms: number | null): number | null;
export function hundredths(ms: number | null): number | null {
  return ms === null ? null : Math.round(ms * 100) / 100;
}

/** Summary of what the mark functions spent between two reads (`marksSpent`). */
export interface MarksSpent {
  readonly by_function: Record<string, [calls: number, selfMs: number]>;
  readonly calls: number;
  readonly self_ms: number;
}

/** What the mark functions spent from the read `before` to the read `after`: the calls and own
 *  time in ms of them all, and of each function whose counts changed, each time rounded to
 *  0.01 ms. */
export function marksSpent(before: MarkStats, after: MarkStats): MarksSpent {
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
