import { closeSync, fstatSync, openSync, readSync, statSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

import { baseUrl, userHeaders } from "./api";
import type { IssuePageKind } from "./awaited-saves";
import {
  CORPUS_ISSUES,
  COUNT_WORK_SQL,
  corpusHostOf,
  expect,
  type Locator,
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

/** Whether the run's server is `main`'s build serving this tree's web
 *  (`DISPATCH_E2E_CORPUS_MAIN_SERVER=1`, with `DISPATCH_E2E_SERVER_BIN` naming that build): it
 *  refuses the stored forms each page sends, so only the case of that refusal runs against it. */
export const ON_MAIN_SERVER = process.env.DISPATCH_E2E_CORPUS_MAIN_SERVER === "1";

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

const ACCESS_LOG_MESSAGE = "dispatch: request";
const ACCESS_LOG_WAIT_MS = 5_000;
const ACCESS_LOG_POLL_MS = 25;
const LOG_FIELD = /(?:^|\s)([\w.]+)=("(?:[^"\\]|\\.)*"|\S*)/g;

/** One request's line of the server's access log (`accesslog.go`'s `write`). */
export interface AccessLine {
  readonly countSource: string | null;
  readonly dbCalls: number;
  readonly dbMs: number;
  readonly elapsedMs: number;
  readonly method: string;
  readonly path: string;
  readonly status: number;
}

/** A request whose line a case reads: its method and its path, without the query. */
export interface LoggedRequest {
  readonly method: string;
  readonly path: string;
}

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
export function accessLinesSince(offset: number): AccessLine[] {
  const fd = openSync(serverLogPath(), "r");
  let text: string;
  try {
    const bytes = Buffer.alloc(Math.max(0, fstatSync(fd).size - offset));
    text = bytes.subarray(0, readSync(fd, bytes, 0, bytes.length, offset)).toString("utf8");
  } finally {
    closeSync(fd);
  }
  const lines: AccessLine[] = [];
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
    const status = Number(value("status"));
    const method = value("method");
    const path = value("path");
    if (
      !Number.isFinite(elapsedMs) ||
      !Number.isFinite(status) ||
      method === undefined ||
      path === undefined
    ) {
      throw new Error(
        `an access line of the server's log lacks its method, path, status or elapsed_ms: ${line}`
      );
    }
    lines.push({
      countSource: value("count_source") ?? null,
      dbCalls: Number(value("db_calls")),
      dbMs: Number(value("db_ms")),
      elapsedMs,
      method,
      path,
      status,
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
      const missing = wanted[taken.length];
      throw new Error(
        `the server's log ${serverLogPath()} holds no line of ${missing?.method} ${missing?.path} written after byte ${offset} within ${ACCESS_LOG_WAIT_MS / 1000} s`
      );
    }
    await sleep(ACCESS_LOG_POLL_MS);
  }
}

/** `POST /api/v1/_test/backlink-hold`: adds `issues` to the keys the server's backlink count
 *  leaves uncounted, beside the keys it holds already; a key that names no issue yet is held from
 *  the issue's creation on. */
export async function holdBacklinkIssues(issues: readonly string[]): Promise<void> {
  const response = await fetch(`${baseUrl}/api/v1/_test/backlink-hold`, {
    body: JSON.stringify({ issues }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, "POST /api/v1/_test/backlink-hold must answer 204").toBe(204);
}

/** `DELETE /api/v1/_test/backlink-hold`, asserting 204: with `issues` it frees only those keys,
 *  so the holds of other rows on the same server stay; with none it frees every key. */
export async function releaseBacklinkHold(issues?: readonly string[]): Promise<void> {
  const headers = await userHeaders("alice");
  const response = await fetch(
    `${baseUrl}/api/v1/_test/backlink-hold`,
    issues === undefined
      ? { headers, method: "DELETE" }
      : {
          body: JSON.stringify({ issues }),
          headers: { ...headers, "Content-Type": "application/json" },
          method: "DELETE",
        }
  );
  expect(response.status, "DELETE /api/v1/_test/backlink-hold must answer 204").toBe(204);
}

/** Reserves the issue document `id` for its author through `POST /api/v1/_test/node-visibility`, so
 *  the count of every other reader leaves it out while the issue's read still lists it. An issue's
 *  own spec is attached to it and today's page draws no issue without one, so this is how an issue
 *  a page can draw comes to a count of 0. */
export async function reserveDocumentForAuthor(id: string): Promise<void> {
  const node = await sql(`select ref_key from artifacts where id = '${id}'`);
  const response = await fetch(`${baseUrl}/api/v1/_test/node-visibility`, {
    body: JSON.stringify({ id: node, kind: "artifact", visibility: "author" }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `POST /api/v1/_test/node-visibility of ${node} must answer 204`).toBe(
    204
  );
}

/** The count control each issue page draws, as `data-referenced-by-control` names it. */
export const COUNT_CONTROL = { new: "margin", today: "pill" } as const;

type CountControl = (typeof COUNT_CONTROL)[IssuePageKind];

interface Rect {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

/** The place in the window and the size, in CSS pixels, of the count's whole control and of the
 *  count box inside it. */
export interface CountRects {
  readonly box: Rect;
  readonly control: Rect;
}

/** One count an issue comes to, and what each issue page draws at it. `act` brings the issue there
 *  from the state before it; the first state has none. `new` is `null` where no count of the issue
 *  is stored, and the new page then draws no number. `today` is always a number: today's page asks
 *  for `stored_or_live`, which answers the live count where none is stored. */
export interface CountState {
  readonly act?: () => Promise<unknown>;
  readonly new: number | null;
  readonly today: number;
}

async function rectOf(element: Locator, what: string): Promise<Rect> {
  await expect(element).toBeVisible();
  const rect = await element.boundingBox();
  if (rect === null) throw new Error(`${what} must have a bounding box`);
  return rect;
}

/** Measures the count box inside today's header pill or the new margin. */
export function countBoxRect(page: Page, variant: CountControl): Promise<Rect> {
  return rectOf(
    page.locator(`[data-referenced-by-control="${variant}"] [data-referenced-by-count-box]`),
    `count box for ${variant}`
  );
}

/** Measures the whole control and its count box, once the page's fonts are loaded. */
export async function countRects(page: Page, variant: CountControl): Promise<CountRects> {
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  return {
    box: await countBoxRect(page, variant),
    control: await rectOf(
      page.locator(`[data-referenced-by-control="${variant}"]`),
      `count control for ${variant}`
    ),
  };
}

/** Fails naming each side of the control or its count box that `change` moved by more than 1 px, and
 *  lets the row go on, so one run names every change that moves them on either page. */
export function expectRectsHeld(before: CountRects, after: CountRects, change: string): void {
  const moved = (["control", "box"] as const).flatMap((part) =>
    (["x", "y", "width", "height"] as const)
      .filter((side) => Math.abs(after[part][side] - before[part][side]) > 1)
      .map((side) => `${part} ${side}: ${before[part][side]} to ${after[part][side]}`)
  );
  expect.soft(moved, `${change} must keep the count control's place and size`).toEqual([]);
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
    await sleep(25);
  }
}

/** Whether each head run reads what its save's mark functions spent (`DISPATCH_E2E_MARK_STATS=1`,
 *  on the head only, since `main` has no such functions): their calls and total and own time,
 *  which the run's line prints beside its writes' `db_ms`. The Job turns `track_functions` on for
 *  the head's database itself; without it, Postgres counts no function. The mark functions are the
 *  catalog difference's (`catalogDifference`), which reads the base's listing from the file
 *  `DISPATCH_E2E_BASE_CATALOG` names. */
export const AWAITED_MARK_STATS = process.env.DISPATCH_E2E_MARK_STATS === "1" && !AWAITED_ON_MAIN;

const CATALOG_DIFFERENCE_SQL = fileURLToPath(
  new URL("./backlink-count-catalog-difference.sql", import.meta.url)
);

interface CatalogDifference {
  readonly triggers: readonly {
    readonly relation: string;
    readonly name: string;
    readonly function: string;
    readonly why: string;
  }[];
  readonly functions: readonly { readonly signature: string; readonly oid: number }[];
  readonly calls: readonly string[];
  readonly failures: readonly unknown[];
}

function psqlArgument(text: string): string {
  return `'${text.replaceAll("\\", "\\\\").replaceAll("'", "''")}'`;
}

let difference: Promise<CatalogDifference> | undefined;

function catalogDifference(): Promise<CatalogDifference> {
  difference ??= (async () => {
    const listing = process.env.DISPATCH_E2E_BASE_CATALOG;
    if (listing === undefined || listing === "") {
      throw new Error(
        "DISPATCH_E2E_BASE_CATALOG must name the base's catalog listing, which backlink-count-catalog-difference.sql writes on the base's database"
      );
    }
    const read = JSON.parse(
      await sql(
        `\\set base_listing_file ${psqlArgument(listing)}`,
        `\\i ${psqlArgument(CATALOG_DIFFERENCE_SQL)}`
      )
    ) as CatalogDifference;
    console.log(JSON.stringify({ check: "c-page:catalog-difference", ...read }));
    if (read.failures.length > 0) {
      throw new Error(`the catalog difference fails: ${JSON.stringify(read.failures)}`);
    }
    return read;
  })();
  return difference;
}

const MARK_STATS_FLUSH_MS = 11_000;

function markStatsSql(functions: CatalogDifference["functions"]): string {
  return `select coalesce(json_object_agg(funcid::regprocedure::text, json_build_array(calls, total_time, self_time)), '{}')
  from pg_stat_user_functions where funcid = any ('{${functions.map(({ oid }) => oid).join(",")}}'::oid[])`;
}

/** One read of the mark functions' counts: the signatures it timed, and each one's calls, total
 *  time and own time in ms so far. */
export interface MarkStats {
  readonly timed: readonly string[];
  readonly counts: Readonly<
    Record<string, readonly [calls: number, totalMs: number, selfMs: number]>
  >;
}

/** Reads the mark functions' counts once every backend has flushed the function counts it held. */
export async function flushedMarkStats(): Promise<MarkStats> {
  const { functions } = await catalogDifference();
  await sleep(MARK_STATS_FLUSH_MS);
  return {
    counts: JSON.parse(await sql(markStatsSql(functions))) as MarkStats["counts"],
    timed: functions.map(({ signature }) => signature),
  };
}

const MARK_STATS_QUIET_MS = 5 * 60_000;

/** Reads the mark functions' counts once no mark function has run for a whole flush interval: two
 *  flushed reads in a row that are equal. The server's own duties write counted relations after
 *  earlier writes (the reference excerpts' reconciliation updates `refs` in batches, and each
 *  update statement calls `issue_backlink_mark_refs`), and a read taken while they run would charge
 *  their calls to the next save. */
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

/** Summary of what the mark functions spent between two reads (`marksSpent`): the signatures it
 *  timed, and the calls, total time and own time of them all and of each one whose counts changed.
 *  The mark functions' time is `total_ms`; `self_ms` is beside it, so a record tells a call of a
 *  slow helper from a slow mark function. */
export interface MarksSpent {
  readonly by_function: Record<string, [calls: number, totalMs: number, selfMs: number]>;
  readonly calls: number;
  readonly self_ms: number;
  readonly timed: readonly string[];
  readonly total_ms: number;
}

/** What the mark functions spent from the read `before` to the read `after`, each time rounded to
 *  0.01 ms. */
export function marksSpent(before: MarkStats, after: MarkStats): MarksSpent {
  const byFunction: Record<string, [calls: number, totalMs: number, selfMs: number]> = {};
  let calls = 0;
  let totalMs = 0;
  let selfMs = 0;
  for (const name of new Set([...Object.keys(before.counts), ...Object.keys(after.counts)])) {
    const [callsBefore, totalBefore, selfBefore] = before.counts[name] ?? [0, 0, 0];
    const [callsAfter, totalAfter, selfAfter] = after.counts[name] ?? [0, 0, 0];
    if (callsAfter === callsBefore && totalAfter === totalBefore && selfAfter === selfBefore) {
      continue;
    }
    byFunction[name] = [
      callsAfter - callsBefore,
      hundredths(totalAfter - totalBefore),
      hundredths(selfAfter - selfBefore),
    ];
    calls += callsAfter - callsBefore;
    totalMs += totalAfter - totalBefore;
    selfMs += selfAfter - selfBefore;
  }
  return {
    by_function: byFunction,
    calls,
    self_ms: hundredths(selfMs),
    timed: after.timed,
    total_ms: hundredths(totalMs),
  };
}
