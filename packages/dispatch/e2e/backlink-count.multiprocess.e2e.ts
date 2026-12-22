/**
 * Browser checks for `c-lag` (plan section 11): two Dispatch processes of the head over one
 * Postgres seeded with the corpus, with `DISPATCH_E2E_B_ENV=DISPATCH_TEST_BACKLINK_WORKER=0` so
 * the background worker runs on process A alone while the open pages and their live sockets are
 * pinned to process B and writes are pinned to process A.
 *
 * Every row carries `@corpus`, imports `test` from `./corpus-test` (no database reset), skips
 * unless `DISPATCH_E2E_CORPUS=1`, and carries a distinct group title so `--grep '<group title>'`
 * selects exactly one group.
 *
 * @stack real two Dispatch processes over one Postgres: the background worker's counts, their
 * notices relayed between the processes and a listener's recovery after its connection breaks
 */

import { execFile } from "node:child_process";
import { closeSync, existsSync, openSync, readFileSync, readSync, statSync } from "node:fs";
import http from "node:http";
import { join } from "node:path";
import { StringDecoder } from "node:string_decoder";
import { setTimeout as sleep } from "node:timers/promises";
import { promisify } from "node:util";

import type { DispatchEvent } from "@legion/contracts";

import { issuePageCountForm } from "../web/src/api/issue-cache";
import type { LiveClientFrame, LiveServerFrame } from "../web/src/api/types";
import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  devSignInError,
  devSignInPath,
  getIssueEvents,
} from "./api";
import type { IssuePageKind } from "./awaited-saves";
import { findDrawingRead, logField, type PageIssueRead } from "./backlink-count-read-time";
import {
  type BrowserContext,
  CORPUS_ISSUES,
  corpusHostOf,
  expect,
  type Locator,
  type Page,
  queryQNull,
  readStoredCounts,
  test,
} from "./corpus-test";
import { harnessPorts } from "./harness-ports";
import { type DispatchProcess, processPinCookie } from "./harness-processes";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { isLiveSocket } from "./live-socket-watch";
import { resetSession, sql } from "./psql";
import type { ProxiedSocket } from "./round-robin-proxy";
import { expectLoadSettled, watchApiRequests } from "./traffic";

const execFileAsync = promisify(execFile);

const LAG_ISSUES = CORPUS_ISSUES.slice(0, 3);
const WARM_RUNS = 10;
const COLD_RUNS = 3;
const WARM_P90_LIMIT_MS = 1_000;
const COLD_RUN_LIMIT_MS = 6_000;
const RECOVERY_LIMIT_MS = 1_000;
const FIRST_FRAME_DRAW_LIMIT_MS = 1_000;
// How many comments the eventless group writes, at most, to time one the test hook indexed: an
// attempt the servers' block index reconciliation indexed first times nothing
// (`writeEventlessCitation`).
const EVENTLESS_ATTEMPTS = 3;
// How long the page must have had no `/api/` request in flight before its first load is counted
// finished.
const FIRST_LOAD_QUIET_MS = 500;

interface SentinelWindow extends Window {
  __dispatchNoReloadToken?: string;
}

interface DrawnWindow extends Window {
  __dispatchCountDrawnAt?: number | undefined;
}

interface ProcessLogs {
  readonly aPath: string;
  readonly bPath: string;
  readonly processA: string;
  readonly processB: string;
}

interface StoredLine {
  readonly claimedAtMs: number;
  readonly committedAtMs: number;
  readonly generation: number;
  readonly issue: string;
  readonly oldestMarkAtMs: number;
  readonly process: string;
}

interface NoticeLine {
  readonly atMs: number;
  readonly issue: string;
  readonly process: string;
  readonly sockets: number;
}

/** The first frame of the page's `backlink_count` subscription of one issue, the one that carries
 *  `count`, as the page's own live socket delivered it to the page. */
interface FirstCountFrame {
  /** When the page's socket delivered the frame, on the page's `Date.now()`: the clock
   *  `watchCountDrawn` stamps the drawing on. */
  readonly atMs: number;
  /** The reader's stored count the frame carried, or null for none. */
  readonly count: number | null;
}

interface FirstFrameWindow extends Window {
  __dispatchFirstCountFrame?: FirstCountFrame;
}

/** The attempt of the eventless group whose comment the test hook indexed, as its sample reads
 *  it. */
interface HookAttempt {
  readonly aOffset: number;
  readonly bOffset: number;
  /** When the page drew the attempt's count, on the page's `Date.now()` (`watchCountDrawn`). */
  readonly drawnAt: number;
  /** From the hook's answer to the draw. */
  readonly elapsedMs: number;
  readonly expectedQ: number;
  /** When the hook answered (`Date.now()`). */
  readonly writeAnswerAt: number;
}

/** Which pass re-indexed the comment `writeEventlessCitation` wrote: the test hook, or the
 *  servers' own block index reconciliation. */
type ReindexPass = "background" | "hook";

/** Nearest-rank p90 of a non-empty array of millisecond durations. */
function nearestRankP90(values: readonly number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  const rank = Math.ceil(0.9 * sorted.length);
  return sorted[Math.max(0, Math.min(sorted.length - 1, rank - 1))] ?? 0;
}

/** Resolves process A's and B's log paths from `DISPATCH_E2E_LOG_A`/`DISPATCH_E2E_LOG_B` or
 *  `DISPATCH_E2E_LOG_DIR`, then asserts A runs the mark loop and B does not. */
function readAndAssertProcessLogs(): ProcessLogs {
  const dir = process.env.DISPATCH_E2E_LOG_DIR;
  const aPath = process.env.DISPATCH_E2E_LOG_A ?? (dir ? join(dir, "dispatch-a.log") : undefined);
  const bPath = process.env.DISPATCH_E2E_LOG_B ?? (dir ? join(dir, "dispatch-b.log") : undefined);
  expect(
    aPath !== undefined && existsSync(aPath),
    `process A log file missing (set DISPATCH_E2E_LOG_A or DISPATCH_E2E_LOG_DIR): ${aPath ?? "unset"}`
  ).toBe(true);
  expect(
    bPath !== undefined && existsSync(bPath),
    `process B log file missing (set DISPATCH_E2E_LOG_B or DISPATCH_E2E_LOG_DIR): ${bPath ?? "unset"}`
  ).toBe(true);

  const aLog = readFileSync(aPath as string, "utf8");
  const bLog = readFileSync(bPath as string, "utf8");

  expect(
    aLog,
    "process A must run the backlink mark loop (must not log DISPATCH_TEST_BACKLINK_WORKER=0)"
  ).not.toContain("the backlink count's mark loop, fill and sweep are off in this process");
  expect(
    bLog,
    "process B must log that its backlink mark loop, fill and sweep are off under DISPATCH_TEST_BACKLINK_WORKER=0"
  ).toContain("the backlink count's mark loop, fill and sweep are off in this process");

  const procMatch = (log: string, label: string): string => {
    const m =
      /msg="dispatch: backlink count (?:definition registered|reporter started)"[^\n]*\bprocess=([^\s"]+)/.exec(
        log
      );
    expect(m, `process ${label} log must record its process id`).not.toBeNull();
    return m?.[1] ?? "";
  };

  const processA = procMatch(aLog, "A");
  const processB = procMatch(bLog, "B");
  expect(processA).not.toBe(processB);

  return { aPath: aPath as string, bPath: bPath as string, processA, processB };
}

/** The log at `path`'s size in bytes now, which a line written after this begins at or after:
 *  taken before the action whose lines a case reads. */
function logOffset(path: string): number {
  return statSync(path).size;
}

/** Reads the log at `path` from the byte `offset` on, and answers the whole lines written there
 *  since. Each call reads only the bytes written since the call before, so a wait that calls it at
 *  every poll never reads the log again from its start; a line still being written has no newline
 *  yet, and is answered at a later call. */
function logReader(path: string, offset: number): () => string {
  const decoder = new StringDecoder("utf8");
  let read = offset;
  let text = "";
  return () => {
    const size = statSync(path).size;
    if (size > read) {
      const fd = openSync(path, "r");
      try {
        const bytes = Buffer.alloc(size - read);
        let filled = 0;
        while (filled < bytes.length) {
          const got = readSync(fd, bytes, filled, bytes.length - filled, read + filled);
          if (got === 0) break;
          filled += got;
        }
        read += filled;
        text += decoder.write(bytes.subarray(0, filled));
      } finally {
        closeSync(fd);
      }
    }
    return text.slice(0, text.lastIndexOf("\n") + 1);
  };
}

function parseStoredLine(logSlice: string, issue: string): StoredLine | undefined {
  const lines = logSlice
    .split("\n")
    .filter(
      (line) =>
        line.includes('msg="dispatch: backlink count stored"') && logField(line, "issue") === issue
    );
  const line = lines.at(-1);
  if (line === undefined) return undefined;
  return {
    claimedAtMs: Date.parse(logField(line, "claimed_at")),
    committedAtMs: Date.parse(logField(line, "committed_at")),
    generation: Number.parseInt(logField(line, "generation"), 10),
    issue,
    oldestMarkAtMs: Date.parse(logField(line, "oldest_mark_at")),
    process: logField(line, "process"),
  };
}

function parseNoticeLine(logSlice: string, issue: string): NoticeLine | undefined {
  const lines = logSlice
    .split("\n")
    .filter(
      (line) =>
        line.includes('msg="dispatch: backlink count notice"') && logField(line, "issue") === issue
    );
  const line = lines.at(-1);
  if (line === undefined) return undefined;
  return {
    atMs: Date.parse(logField(line, "at")),
    issue,
    process: logField(line, "process"),
    sockets: Number.parseInt(logField(line, "sockets"), 10),
  };
}

/** Sends an HTTP request directly to process A or B (bypassing the round-robin proxy's `/_test/`
 *  broadcast) with the proxy's `Host` header so the dev sign-in host fence admits it. `signal`
 *  ends a request that is still unanswered (`holdRelayScans`). */
function sendToProcess(
  target: DispatchProcess,
  method: "DELETE" | "GET" | "POST" | "PUT",
  path: string,
  body?: unknown,
  signal?: AbortSignal
): Promise<{ readonly body: string; readonly status: number }> {
  const ports = harnessPorts();
  const targetPort = target === "a" ? ports.dispatchA.port : ports.dispatchB.port;
  const proxyPort = ports.dispatch.port;
  expect(targetPort, `port for Dispatch ${target.toUpperCase()} must be set`).toBeGreaterThan(0);
  const payload = body === undefined ? undefined : JSON.stringify(body);
  const { promise, reject, resolve } = Promise.withResolvers<{
    readonly body: string;
    readonly status: number;
  }>();
  const req = http.request(
    {
      headers: {
        Authorization: "Bearer e2e-token",
        Host: `127.0.0.1:${proxyPort}`,
        ...(payload === undefined
          ? {}
          : {
              "Content-Length": Buffer.byteLength(payload),
              "Content-Type": "application/json",
            }),
      },
      hostname: "127.0.0.1",
      method,
      path,
      port: targetPort,
      signal,
    },
    (res) => {
      const chunks: Buffer[] = [];
      res.on("data", (chunk: Buffer) => chunks.push(chunk));
      res.on("end", () => {
        resolve({
          body: Buffer.concat(chunks).toString("utf8"),
          status: res.statusCode ?? 0,
        });
      });
    }
  );
  req.on("error", reject);
  if (payload !== undefined) req.write(payload);
  req.end();
  return promise;
}

/** Pins `context` to process B (HTTP and live WebSocket alike) and signs it in as `login`. */
async function signInPinnedToB(context: BrowserContext, login: string): Promise<void> {
  const origin = new URL(baseUrl);
  await context.addCookies([
    {
      domain: origin.hostname,
      name: processPinCookie,
      path: "/",
      value: "b",
    },
  ]);
  const signInRes = await context.request.get(devSignInPath(login), { maxRedirects: 0 });
  if (signInRes.status() !== 302) {
    throw devSignInError(login, signInRes.status(), await signInRes.text());
  }
}

/** Signs `page`'s browser context in pinned to process B (`signInPinnedToB`) and opens `issue`
 *  on today's page or the new page, returning the locator of its count control. */
async function openIssuePinnedToB(
  page: Page,
  issue: string,
  pageKind: IssuePageKind,
  login = "alice"
): Promise<{
  readonly control: Locator;
  readonly sentinel: string;
}> {
  await signInPinnedToB(page.context(), login);
  if (pageKind === "new") {
    await withIssuePage(page.context(), login);
    await gotoIssue(page, `/issues/${issue}`);
    await openDetails(page);
  } else {
    await page.goto(`/issues/${issue}`);
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    // Today's header draws Referenced by in its Details, which the reader opens.
    await openIssueDetails(page);
  }
  const sentinel = `no-reload-${Date.now()}-${Math.random().toString(36).slice(2)}`;
  await page.evaluate((token) => {
    (window as SentinelWindow).__dispatchNoReloadToken = token;
  }, sentinel);
  const control = page.locator(countControlSelector(pageKind));
  await expect(control).toBeVisible();
  return { control, sentinel };
}

/** The count control `pageKind` draws: today's header pill, or the new page's margin row. */
function countControlSelector(pageKind: IssuePageKind): string {
  return pageKind === "new"
    ? '[data-referenced-by-control="margin"]'
    : '[data-referenced-by-control="pill"]';
}

/** Whether a request is the page's read of `issue` itself in its count form: a GET of exactly
 *  `/api/v1/issues/<issue>` whose `referenced_by_count` is `form`, and of none of the issue's other
 *  routes (`/summary`, `/events` and so on). */
function isPageIssueRead(method: string, url: string, issue: string, form: string): boolean {
  const parsed = new URL(url, baseUrl);
  return (
    method === "GET" &&
    parsed.pathname === `/api/v1/issues/${issue}` &&
    parsed.searchParams.get("referenced_by_count") === form
  );
}

/** Records in the page, from its next load on, the first frame of its `backlink_count`
 *  subscription of `issue`: the one that carries `count`, which no notice carries. An init script
 *  hands each live socket the page opens a `message` listener of its own, added in the socket's
 *  constructor and so before the page's own listener, which stamps the frame on the page's
 *  `Date.now()` as the socket hands it to the page: the clock `watchCountDrawn` stamps the drawing
 *  on. It reads each message and changes, holds and drops none, as the wrapped socket of
 *  `doc-reload-line.e2e.ts` does. Call it before the page opens the issue; what it answers is
 *  undefined until that frame has arrived. */
async function watchFirstCountFrame(
  page: Page,
  issue: string
): Promise<() => Promise<FirstCountFrame | undefined>> {
  await page.addInitScript((issue) => {
    const Native = window.WebSocket;
    window.WebSocket = class extends Native {
      constructor(url: string | URL, protocols?: string | string[]) {
        super(url, protocols);
        if (new URL(String(url), window.location.href).pathname !== "/ws/live") return;
        const onMessage = ({ data }: MessageEvent) => {
          const atMs = Date.now();
          const watched = window as FirstFrameWindow;
          if (watched.__dispatchFirstCountFrame !== undefined) {
            this.removeEventListener("message", onMessage);
            return;
          }
          if (typeof data !== "string" || !data.includes('"backlink_count"')) return;
          const frame = JSON.parse(data) as LiveServerFrame;
          if (
            frame.type !== "backlink_count" ||
            frame.issue !== issue ||
            frame.count === undefined
          ) {
            return;
          }
          watched.__dispatchFirstCountFrame = { atMs, count: frame.count };
          this.removeEventListener("message", onMessage);
        };
        this.addEventListener("message", onMessage);
      }
    };
  }, issue);
  return () => page.evaluate(() => (window as FirstFrameWindow).__dispatchFirstCountFrame);
}

/** Records in the page when (`Date.now()`) the count control `selector` first names `name`, into
 *  `__dispatchCountDrawnAt`, which `countDrawnAt` reads. An observer sees the name change in the
 *  task that changed it, where a locator assertion from this process sees it only at its next try,
 *  up to 500 ms later, and no query or locator assertion of this process moves the time it
 *  records. It is installed before the write or the release whose drawing it times, so it fails
 *  where the control names `name` already: that drawing came before what it would be timed from. */
async function watchCountDrawn(page: Page, selector: string, name: string): Promise<void> {
  // One instant's answer is safe here: the watch goes in before the write or release it times, so
  // the control must not name `name` yet, and naming it at any instant already proves the timing
  // would start after the drawing; no later state undoes that, so there is nothing to settle on.
  const already = await page.evaluate(
    ({ name, selector }) => {
      const drawn = window as DrawnWindow;
      drawn.__dispatchCountDrawnAt = undefined;
      const named = (): boolean =>
        document.querySelector(selector)?.getAttribute("aria-label") === name;
      if (named()) return true;
      const observer = new MutationObserver(() => {
        if (!named()) return;
        drawn.__dispatchCountDrawnAt = Date.now();
        observer.disconnect();
      });
      observer.observe(document, {
        attributeFilter: ["aria-label"],
        attributes: true,
        childList: true,
        subtree: true,
      });
      return false;
    },
    { name, selector }
  );
  if (already) {
    throw new Error(
      `the count control ${selector} names ${name} already, before what its drawing is timed from`
    );
  }
}

/** When the page drew its count control naming `name`, on the page's `Date.now()`, as
 *  `watchCountDrawn` recorded it; fails where it recorded none. Read once a locator assertion of
 *  this process has seen the control name `name`. */
async function countDrawnAt(page: Page, name: string): Promise<number> {
  const drawnAt = await page.evaluate(() => (window as DrawnWindow).__dispatchCountDrawnAt);
  expect(drawnAt, `the page recorded no time at which its control named ${name}`).toBeDefined();
  return drawnAt as number;
}

/** Whether a `backlink_count` subscription of `issue` stands at process B's subscribe hold now
 *  (`GET /api/v1/_test/backlink-subscribe-hold`). */
async function subscribeHeldOnB(issue: string): Promise<boolean> {
  const path = `/api/v1/_test/backlink-subscribe-hold?issue=${encodeURIComponent(issue)}`;
  const res = await sendToProcess("b", "GET", path);
  expect(res.status, `GET ${path} on process B failed: ${res.status} ${res.body}`).toBe(200);
  const body: unknown = JSON.parse(res.body);
  if (typeof body !== "object" || body === null || !("held" in body)) {
    throw new Error(`GET ${path} on process B answered no held flag: ${res.body}`);
  }
  return body.held === true;
}

/** The `referenced_by_count` of an issue read's answer: a number, or null for none. */
function referencedByCount(body: unknown): number | null {
  if (typeof body !== "object" || body === null || !("referenced_by_count" in body)) {
    throw new Error("the issue read answered no referenced_by_count");
  }
  const count = body.referenced_by_count;
  if (count !== null && typeof count !== "number") {
    throw new Error(`the issue read answered referenced_by_count ${JSON.stringify(count)}`);
  }
  return count;
}

/** Records, from here on, each answer of the page's GET of `issue` itself, in any count form: when
 *  the request started and its answer ended on the browser's clock, the clock `watchCountDrawn`
 *  stamps the drawing on, and the referenced_by_count it answered. A run's record takes its read
 *  time from B's access line of the read whose answer drew the count (`findDrawingRead`), which
 *  only these records tell. */
function watchIssueReads(page: Page, issue: string): PageIssueRead[] {
  const reads: PageIssueRead[] = [];
  page.on("response", (res) => {
    const request = res.request();
    if (
      !res.ok() ||
      request.method() !== "GET" ||
      new URL(res.url()).pathname !== `/api/v1/issues/${issue}`
    ) {
      return;
    }
    void res.json().then(
      (body: unknown) => {
        const timing = request.timing();
        if (timing.responseEnd < 0) return;
        reads.push({
          count: referencedByCount(body),
          endedAtMs: timing.startTime + timing.responseEnd,
          startedAtMs: timing.startTime,
        });
      },
      () => undefined
    );
  });
  return reads;
}

/** The live sockets (`/ws/live`) the round-robin proxy has relayed to process B, open or closed,
 *  in the order they opened (`GET /_proxy/sockets`). */
async function liveSocketsOnB(): Promise<ProxiedSocket[]> {
  const res = await fetch(`${baseUrl}/_proxy/sockets`);
  expect(res.status, "GET /_proxy/sockets must answer 200").toBe(200);
  return ((await res.json()) as ProxiedSocket[]).filter(
    (s) => s.path.startsWith("/ws/live") && s.upstream === "b"
  );
}

/** Every frame a page's live sockets sent and received, whole and in order. */
interface LiveFrames {
  readonly received: LiveServerFrame[];
  readonly sent: LiveClientFrame[];
}

/** Records every frame the page's live sockets send and receive from here on: call it before the
 *  page opens one. */
function watchLiveFrames(page: Page): LiveFrames {
  const frames: LiveFrames = { received: [], sent: [] };
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    socket.on("framesent", ({ payload }) => {
      frames.sent.push(JSON.parse(String(payload)) as LiveClientFrame);
    });
    socket.on("framereceived", ({ payload }) => {
      frames.received.push(JSON.parse(String(payload)) as LiveServerFrame);
    });
  });
  return frames;
}

/** The most events one page of `GET /api/v1/issues/{key}/events` holds (`maxEventPage`,
 *  packages/envoy/internal/dispatch/api/events.go). */
const EVENT_PAGE = 200;

/** The `seq` of `issue`'s newest event on process A, or 0 where it holds none: a cursor that every
 *  event appended to the issue after the read stands after, since each append moves the issue's
 *  own sequence in its transaction (`issueEventSequence`, events.go). */
async function newestEventSeq(issue: string): Promise<number> {
  const [newest] = await getIssueEvents(issue, { limit: 1, order: "desc" }, { process: "a" });
  return newest?.seq ?? 0;
}

/** Every event of `issue` after the sequence `after`, on process A, in sequence order: read page
 *  by page from that cursor until a page holds fewer than `EVENT_PAGE`, so no full page hides one
 *  appended after it. */
async function eventsAfter(issue: string, after: number): Promise<DispatchEvent[]> {
  const events: DispatchEvent[] = [];
  for (let from = after; ; ) {
    const batch = await getIssueEvents(issue, { after: from, limit: EVENT_PAGE }, { process: "a" });
    events.push(...batch);
    const last = batch.at(-1);
    if (last === undefined || batch.length < EVENT_PAGE) return events;
    from = last.seq;
  }
}

/** Asserts that no event appended to `issue`'s log after the sequence `after` names a backlink
 *  count, reading every one of them (`eventsAfter`), and answers the sequence of the newest one it
 *  read, or `after` where none was appended: the next check's cursor, so the checks of a case's
 *  runs together read every event appended since its first cursor. */
async function assertNoCountEvent(issue: string, after: number): Promise<number> {
  const events = await eventsAfter(issue, after);
  const countEvents = events.filter((ev) => /backlink|referenced_by/i.test(ev.type));
  expect(
    countEvents.map((ev) => ev.type),
    `${issue}'s event log must hold no entry for the backlink count`
  ).toEqual([]);
  return events.at(-1)?.seq ?? after;
}

/** Whether `res` is the reindex hook's refusal of `commentId` as a source a write moved after the
 *  hook listed it: 500 TEST_HOOK_FAILED, "call it again" (`reindexOwedText`,
 *  packages/envoy/internal/dispatch/api/backlink_test_hooks.go). */
function movedRefusal(
  res: { readonly body: string; readonly status: number },
  commentId: string
): boolean {
  if (res.status !== 500) return false;
  let body: unknown;
  try {
    body = JSON.parse(res.body);
  } catch {
    return false;
  }
  return (
    typeof body === "object" &&
    body !== null &&
    "code" in body &&
    body.code === "TEST_HOOK_FAILED" &&
    "error" in body &&
    body.error === `a write moved the comment ${commentId} the hook listed; call it again`
  );
}

/** Writes a comment on `host` that cites with no event: inserts its row with `body` directly and
 *  queues it in block_grammar_owed, with no refs yet, then calls POST /api/v1/_test/reindex-owed
 *  on process A, which re-indexes the oldest comment, ask or message a queue owes
 *  (`refs.ReindexOwed`) and appends no event. It answers which pass indexed the comment.
 *
 *  The hook can refuse with no defect of the product's. The servers' own block index
 *  reconciliation (`docs.Service.RunBlockIndexReconciliation`, every
 *  `BlockIndexReconcileInterval`, 30 s, on the one process that holds its lease) drains the same
 *  queue with the same `refs.ReindexOwed`. When its tick lands between the insert and the hook's
 *  listing, it indexes the comment first and settles the owed row in the same transaction; the
 *  hook then finds the row it listed gone (`refs.StillOwed`) and answers 500 TEST_HOOK_FAILED "a
 *  write moved the comment <id> the hook listed; call it again". The comment is indexed all the
 *  same, with no event, at a moment the caller did not see: on that refusal this waits until
 *  block_grammar_owed holds no row for the comment, and answers "background". Any other answer
 *  fails with its status and body. */
async function writeEventlessCitation(host: string, body: string): Promise<ReindexPass> {
  const commentId = (
    await sql(
      `with inserted as (
         insert into comments (issue_key, author, body)
         values ('${host}', '{"kind":"user","id":"alice"}'::jsonb, '${body}')
         returning id
       ),
       queued as (
         insert into block_grammar_owed (kind, id)
         select 'comment', id from inserted
         on conflict do nothing
       )
       select id::text from inserted`
    )
  ).trim();
  expect(commentId).not.toBe("");

  const hookRes = await sendToProcess("a", "POST", "/api/v1/_test/reindex-owed");
  if (hookRes.status === 204) return "hook";
  expect(
    movedRefusal(hookRes, commentId),
    `POST /api/v1/_test/reindex-owed on process A failed: ${hookRes.status} ${hookRes.body}`
  ).toBe(true);
  await expect
    .poll(
      async () =>
        (
          await sql(
            `select count(*) from block_grammar_owed where kind = 'comment' and id = '${commentId}'::uuid`
          )
        ).trim(),
      {
        message: `the reindex hook found comment ${commentId} moved, yet block_grammar_owed still owes it an index, so no other pass indexed it`,
        timeout: 15_000,
      }
    )
    .toBe("0");
  return "background";
}

/** Terminates process B's `dispatch-backlink-relay <processB>` listening connection in Postgres. */
async function terminateProcessBRelay(processB: string): Promise<number> {
  const appName = `dispatch-backlink-relay ${processB}`;
  const terminatedRaw = (
    await sql(
      `select count(*)::int from (
         select pg_terminate_backend(pid)
         from pg_stat_activity
         where datname = current_database()
           and application_name = '${appName.replace(/'/g, "''")}'
       ) t`
    )
  ).trim();
  return Number.parseInt(terminatedRaw, 10) || 0;
}

/** How many `dispatch-backlink-relay <processB>` backends `pg_stat_activity` shows now: process B's
 *  relay listening connections. */
async function processBRelayListeners(processB: string): Promise<number> {
  const appName = `dispatch-backlink-relay ${processB}`;
  const raw = (
    await sql(
      `select count(*)::int from pg_stat_activity
       where datname = current_database()
         and application_name = '${appName.replace(/'/g, "''")}'`
    )
  ).trim();
  return Number.parseInt(raw, 10) || 0;
}

/** Waits until `pg_stat_activity` shows a `dispatch-backlink-relay <processB>` backend, and answers
 *  when the newest one started (`backend_start`), in epoch milliseconds on Postgres's clock: the
 *  start of process B's relay listening connection, which comes before its LISTEN. */
async function waitForProcessBRelayBackendStart(processB: string): Promise<number> {
  const appName = `dispatch-backlink-relay ${processB}`;
  let startedAt = "";
  await expect
    .poll(
      async () => {
        startedAt = (
          await sql(
            `select (extract(epoch from backend_start) * 1000)::bigint from pg_stat_activity
             where datname = current_database()
               and application_name = '${appName.replace(/'/g, "''")}'
             order by backend_start desc
             limit 1`
          )
        ).trim();
        return startedAt;
      },
      {
        message: `pg_stat_activity shows no ${appName} backend: process B's relay never listened again`,
        timeout: 15_000,
      }
    )
    .not.toBe("");
  return Number.parseInt(startedAt, 10);
}

/** Waits until process B has an active `dispatch-backlink-relay <processB>` backend listening. */
async function waitForProcessBRelayListening(processB: string): Promise<number> {
  await expect.poll(() => processBRelayListeners(processB), { timeout: 15_000 }).toBeGreaterThan(0);
  return Date.now();
}

/** The test hook that holds process B's backlink count relay at the scan after its next LISTEN,
 *  once that LISTEN has committed and before the scan reads which counts moved
 *  (`pauseBacklinkRelay`, packages/envoy/internal/dispatch/api/backlink_test_hooks.go). */
const RELAY_PAUSE = "/api/v1/_test/backlink-relay-pause";

/** Process B's relay held at the scan after its next LISTEN (`RELAY_PAUSE`). */
interface RelayHold {
  /** The hold's arm, `{held: true}`, which answers once the relay stands there. */
  readonly armed: Promise<{ readonly body: string; readonly status: number }>;
  /** Lets the held scan go on, `{held: false}`, and fails unless process B answers 204. However
   *  often it is called it sends one release and answers that one, so a case's own release and
   *  its `finally` both call it. It first ends an arm that is still unanswered, whose end lets the
   *  hold go on process B too, so no request is left waiting on a relay that never stands there. */
  readonly release: () => Promise<void>;
}

/** Arms the hold of process B's relay (`RelayHold`). */
function holdRelayScans(): RelayHold {
  const arming = new AbortController();
  const armed = sendToProcess("b", "PUT", RELAY_PAUSE, { held: true }, arming.signal);
  // A case that fails before it reads the arm, or whose release ends it, leaves no rejection
  // unhandled; a case that reads the arm still meets its failure.
  void armed.catch(() => undefined);
  let released: Promise<void> | undefined;
  return {
    armed,
    release: () => {
      if (released === undefined) {
        arming.abort();
        released = sendToProcess("b", "PUT", RELAY_PAUSE, { held: false }).then((res) => {
          expect(
            res.status,
            `PUT ${RELAY_PAUSE} held=false failed: ${res.status} ${res.body}`
          ).toBe(204);
        });
      }
      return released;
    },
  };
}

/** Runs `steps`, a case's cleanups from its `finally`, in order, each whatever an earlier one
 *  threw. Where the case `passed`, the first cleanup failure is thrown, and any later one is
 *  written to stderr. Where it failed, its own failure is the one the `finally` passes on, so each
 *  cleanup failure is written to stderr beside it and none takes its place. */
async function cleanUp(passed: boolean, steps: readonly (() => Promise<unknown>)[]): Promise<void> {
  const failures: unknown[] = [];
  for (const step of steps) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  const [first, ...later] = failures;
  for (const failure of passed ? later : failures) {
    console.error("a cleanup of this case failed:", failure);
  }
  if (passed && failures.length > 0) throw first;
}

/** Matches one timed sample to A's `backlink count stored` line and B's `backlink count notice`
 *  line, failing if either is absent or names the wrong process, and logs the full split. */
async function matchAndRecordSample(params: {
  readonly aOffset: number;
  /** How many attempts before this one the servers' block index reconciliation indexed first
   *  (`writeEventlessCitation`): the eventless group's alone. */
  readonly backgroundAttempts?: number;
  readonly bOffset: number;
  readonly check: string;
  readonly drawnAtEpochMs: number;
  readonly expectedQNull: number;
  readonly issue: string;
  readonly logs: ProcessLogs;
  readonly pageKind: IssuePageKind | "both";
  /** Each answer of the page's reads of the issue so far (`watchIssueReads`), every page's. */
  readonly pageReads: () => readonly PageIssueRead[];
  readonly run: number;
  readonly writeAnswerAtEpochMs: number;
}): Promise<void> {
  let stored: StoredLine | undefined;
  let notice: NoticeLine | undefined;
  const readProcessALog = logReader(params.logs.aPath, params.aOffset);
  const readProcessBLog = logReader(params.logs.bPath, params.bOffset);

  await expect
    .poll(
      () => {
        stored = parseStoredLine(readProcessALog(), params.issue);
        notice = parseNoticeLine(readProcessBLog(), params.issue);
        return stored !== undefined && notice !== undefined;
      },
      { timeout: 10_000 }
    )
    .toBe(true);

  expect(
    stored,
    `sample missing process A backlink count stored line for ${params.issue}`
  ).toBeDefined();
  expect(
    notice,
    `sample missing process B backlink count notice line for ${params.issue}`
  ).toBeDefined();
  expect(stored?.process, "stored line must name process A").toBe(params.logs.processA);
  expect(notice?.process, "notice line must name process B").toBe(params.logs.processB);

  // The page records a read once it has read the answer's body, which may come after the drawing
  // and after the lines above, so the read is looked for again every 100 ms for up to 5 s.
  const committedAtMs = (stored as StoredLine).committedAtMs;
  const lookForDrawingRead = () =>
    findDrawingRead(
      readProcessBLog(),
      params.issue,
      committedAtMs,
      params.drawnAtEpochMs,
      params.expectedQNull,
      params.pageReads()
    );
  let drawing = lookForDrawingRead();
  for (
    const lookedUntil = Date.now() + 5_000;
    drawing === undefined && Date.now() < lookedUntil;
  ) {
    // The page's record of the drawing read is still on its way from the browser to this process.
    await sleep(100);
    drawing = lookForDrawingRead();
  }

  const s = stored as StoredLine;
  const n = notice as NoticeLine;
  const totalMs = Math.max(0, params.drawnAtEpochMs - params.writeAnswerAtEpochMs);
  console.log(
    JSON.stringify({
      background_attempts: params.backgroundAttempts,
      check: params.check,
      count_ms: Math.max(0, s.committedAtMs - s.claimedAtMs),
      drawing_total_ms: totalMs,
      expected_q_null: params.expectedQNull,
      generation: s.generation,
      issue: params.issue,
      notice_ms: Math.max(0, n.atMs - s.committedAtMs),
      page: params.pageKind,
      process_a: s.process,
      process_b: n.process,
      read_elapsed_ms: drawing?.elapsedMs ?? null,
      read_start_after_commit_ms: drawing?.startAfterCommitMs ?? null,
      run: params.run,
      wait_for_worker_ms: Math.max(0, s.claimedAtMs - params.writeAnswerAtEpochMs),
      worker_start_ms: Math.max(0, s.claimedAtMs - s.oldestMarkAtMs),
    })
  );
  // The record splits each run's time into the wait for the worker, the worker's start, the
  // count, the notice, the read and the drawing (Verification c-lag): a run for which process B
  // logged no read of the issue that answered the drawn count measured no read.
  expect(
    drawing,
    `run ${params.run} of ${params.issue} (${params.pageKind}): process B's log holds no access-log line of a GET of the issue that ended at or after the count's commit on A and by the time the page drew the count and whose answer the page recorded as ${params.expectedQNull}, so the record has no read time`
  ).toBeDefined();
}

// ---------------------------------------------------------------------------
// 1. Warm runs (10 runs per issue and page, p90 <= 1 s)
// ---------------------------------------------------------------------------

for (const issue of LAG_ISSUES) {
  for (const pageKind of ["today", "new"] as const) {
    test(`warm runs draw the new number within 1 s at p90 — ${issue} (${pageKind}) @corpus`, async ({
      corpus,
      page,
    }) => {
      const logs = readAndAssertProcessLogs();
      const host = corpusHostOf(issue);
      const { control, sentinel } = await openIssuePinnedToB(page, issue, pageKind);
      const issueReads = watchIssueReads(page, issue);
      await waitForProcessBRelayListening(logs.processB);

      const initialQ = await corpus.queryQNull(issue);
      await expect(control).toHaveAccessibleName(`Referenced by (${initialQ})`);

      // The count the page shows before each run, which the run's citation moves by one, and the
      // event cursor each run's check reads on from.
      let shownQ = initialQ;
      let eventsFrom = await newestEventSeq(issue);
      const elapsedList: number[] = [];
      for (let run = 1; run <= WARM_RUNS; run++) {
        if (run > 1) {
          await corpus.verify();
        }
        const aOffset = logOffset(logs.aPath);
        const bOffset = logOffset(logs.bPath);
        // The page's own record of its drawing, installed before the write: neither the oracle's
        // read nor this process's locator retries below reach the time it records.
        const drawnName = `Referenced by (${shownQ + 1})`;
        await watchCountDrawn(page, countControlSelector(pageKind), drawnName);

        await createComment(
          host,
          { body: `c-lag warm run ${run} (${pageKind}) citing dispatch://${issue}.` },
          { process: "a" }
        );
        const writeAnswerAt = Date.now();
        corpus.recordDelta(issue, { comment_block_links: 1, mentions: 1 });

        await expect(control).toHaveAccessibleName(drawnName, { timeout: 15_000 });
        const drawnAt = await countDrawnAt(page, drawnName);
        const elapsedMs = drawnAt - writeAnswerAt;
        elapsedList.push(elapsedMs);
        const expectedQ = await corpus.queryQNull(issue);
        expect(expectedQ, `run ${run}'s citation moved Q(NULL) of ${issue} from ${shownQ}`).toBe(
          shownQ + 1
        );
        shownQ = expectedQ;

        await matchAndRecordSample({
          aOffset,
          bOffset,
          check: "c-lag:warm",
          drawnAtEpochMs: drawnAt,
          expectedQNull: expectedQ,
          issue,
          logs,
          pageKind,
          pageReads: () => issueReads,
          run,
          writeAnswerAtEpochMs: writeAnswerAt,
        });
        eventsFrom = await assertNoCountEvent(issue, eventsFrom);
      }

      const currentToken = await page.evaluate(
        () => (window as SentinelWindow).__dispatchNoReloadToken
      );
      expect(currentToken, "page must not reload during warm runs").toBe(sentinel);

      const p90 = nearestRankP90(elapsedList);
      console.log(
        JSON.stringify({
          check: "c-lag:warm:summary",
          issue,
          p90_ms: Math.round(p90 * 100) / 100,
          page: pageKind,
          runs_ms: elapsedList.map((v) => Math.round(v * 100) / 100),
        })
      );
      expect(
        p90,
        `warm p90 for ${issue} (${pageKind}) was ${p90.toFixed(1)} ms, want <= ${WARM_P90_LIMIT_MS} ms`
      ).toBeLessThanOrEqual(WARM_P90_LIMIT_MS);
    });
  }
}

// ---------------------------------------------------------------------------
// 2. Cold runs (3 runs per issue and page, each <= 6 s)
// ---------------------------------------------------------------------------

for (const issue of LAG_ISSUES) {
  for (const pageKind of ["today", "new"] as const) {
    test(`cold runs draw it within 6 s — ${issue} (${pageKind}) @corpus`, async ({
      corpus,
      page,
    }) => {
      const logs = readAndAssertProcessLogs();
      const host = corpusHostOf(issue);
      const coldScript = process.env.DISPATCH_E2E_COLD_SCRIPT;
      // A cold run is one before which Postgres restarted and the issue's pages were pushed out
      // of memory (plan section 8, Verification's "Cold"); with no script that does that, each
      // run is a warm run, and the check has no cold sample.
      expect(
        coldScript,
        "DISPATCH_E2E_COLD_SCRIPT names no script that restarts Postgres and drops the issue's pages, so no run is cold"
      ).toBeTruthy();
      const { control } = await openIssuePinnedToB(page, issue, pageKind);
      const issueReads = watchIssueReads(page, issue);
      await waitForProcessBRelayListening(logs.processB);

      // The count the page shows before each run, which the run's citation moves by one, and the
      // event cursor each run's check reads on from, both read before the first run's script, so
      // no read of them reaches Postgres between a script and its run.
      let shownQ = await corpus.queryQNull(issue);
      await expect(control).toHaveAccessibleName(`Referenced by (${shownQ})`);
      let eventsFrom = await newestEventSeq(issue);
      for (let run = 1; run <= COLD_RUNS; run++) {
        if (run > 1) {
          await corpus.verify();
        }
        // The script restarts Postgres, so close this worker's psql first. Pass the script the
        // ports the harness resolved for processes A and B as environment variables.
        resetSession();
        const ports = harnessPorts();
        const { stdout, stderr } = await execFileAsync("bash", [coldScript as string], {
          env: {
            ...process.env,
            [ports.dispatchA.variable]: String(ports.dispatchA.port),
            [ports.dispatchB.variable]: String(ports.dispatchB.port),
          },
        });
        console.log(
          JSON.stringify({
            check: "c-lag:cold:prep",
            issue,
            page: pageKind,
            run,
            stderr: stderr.trim(),
            stdout: stdout.trim(),
          })
        );
        await waitForProcessBRelayListening(logs.processB);

        const aOffset = logOffset(logs.aPath);
        const bOffset = logOffset(logs.bPath);
        // The page's own record of its drawing, installed before the write: neither the oracle's
        // read nor this process's locator retries below reach the time it records, and the oracle
        // reads the cold database only once the page has drawn.
        const drawnName = `Referenced by (${shownQ + 1})`;
        await watchCountDrawn(page, countControlSelector(pageKind), drawnName);

        await createComment(
          host,
          { body: `c-lag cold run ${run} (${pageKind}) citing dispatch://${issue}.` },
          { process: "a" }
        );
        const writeAnswerAt = Date.now();
        corpus.recordDelta(issue, { comment_block_links: 1, mentions: 1 });

        await expect(control).toHaveAccessibleName(drawnName, { timeout: 30_000 });
        const drawnAt = await countDrawnAt(page, drawnName);
        const elapsedMs = drawnAt - writeAnswerAt;
        const expectedQ = await corpus.queryQNull(issue);
        expect(expectedQ, `run ${run}'s citation moved Q(NULL) of ${issue} from ${shownQ}`).toBe(
          shownQ + 1
        );
        shownQ = expectedQ;

        await matchAndRecordSample({
          aOffset,
          bOffset,
          check: "c-lag:cold",
          drawnAtEpochMs: drawnAt,
          expectedQNull: expectedQ,
          issue,
          logs,
          pageKind,
          pageReads: () => issueReads,
          run,
          writeAnswerAtEpochMs: writeAnswerAt,
        });
        eventsFrom = await assertNoCountEvent(issue, eventsFrom);
        expect(
          elapsedMs,
          `cold run ${run} for ${issue} (${pageKind}) took ${elapsedMs.toFixed(1)} ms, want <= ${COLD_RUN_LIMIT_MS} ms`
        ).toBeLessThanOrEqual(COLD_RUN_LIMIT_MS);
      }
    });
  }
}

// ---------------------------------------------------------------------------
// 3. Eventless write (POST /api/v1/_test/reindex-owed on process A) <= 1 s
// ---------------------------------------------------------------------------

for (const issue of LAG_ISSUES) {
  for (const pageKind of ["today", "new"] as const) {
    test(`an eventless write is drawn within 1 s — ${issue} (${pageKind}) @corpus`, async ({
      corpus,
      page,
    }) => {
      const logs = readAndAssertProcessLogs();
      const host = corpusHostOf(issue);
      const { control, sentinel } = await openIssuePinnedToB(page, issue, pageKind);
      const issueReads = watchIssueReads(page, issue);
      await waitForProcessBRelayListening(logs.processB);

      let beforeQ = await corpus.queryQNull(issue);
      await expect(control).toHaveAccessibleName(`Referenced by (${beforeQ})`);

      // The writes go to the host and their count to the issue: each one's newest event before the
      // first attempt is a cursor that every event appended to it since stands after.
      const hostEventsFrom = await newestEventSeq(host);
      const issueEventsFrom = await newestEventSeq(issue);

      // Each attempt writes a citing comment with no event (writeEventlessCitation), and its time
      // runs from the hook's answer. A comment the servers' block index reconciliation indexed
      // before the hook did times nothing: its links were indexed all the same, so its delta is
      // recorded and the page's draw of its count awaited, and the next attempt writes a new
      // comment from a count the page shows, with log offsets of its own. Every attempt is
      // eventless, so none of them appends an event to the host or to the issue.
      let backgroundAttempts = 0;
      let hookAttempt: HookAttempt | undefined;
      for (let attempt = 1; attempt <= EVENTLESS_ATTEMPTS; attempt++) {
        const aOffset = logOffset(logs.aPath);
        const bOffset = logOffset(logs.bPath);
        // The page's own record of its drawing, installed before the write: neither the oracle's
        // read nor this process's locator retries below reach the time it records.
        const drawnName = `Referenced by (${beforeQ + 1})`;
        await watchCountDrawn(page, countControlSelector(pageKind), drawnName);
        const pass = await writeEventlessCitation(
          host,
          `Eventless reindex ${attempt} cites dispatch://${issue}.`
        );
        const writeAnswerAt = Date.now();
        corpus.recordDelta(issue, { comment_block_links: 1, mentions: 1 });

        await expect(control).toHaveAccessibleName(drawnName, { timeout: 15_000 });
        const drawnAt = await countDrawnAt(page, drawnName);
        const expectedQ = await corpus.queryQNull(issue);
        expect(expectedQ).toBe(beforeQ + 1);
        if (pass === "hook") {
          const elapsedMs = drawnAt - writeAnswerAt;
          hookAttempt = { aOffset, bOffset, drawnAt, elapsedMs, expectedQ, writeAnswerAt };
          break;
        }
        backgroundAttempts++;
        beforeQ = expectedQ;
      }
      expect(
        hookAttempt,
        `the servers' block index reconciliation indexed the comment of each of the ${EVENTLESS_ATTEMPTS} attempts before the test hook did, so no attempt timed an eventless write`
      ).toBeDefined();
      const { aOffset, bOffset, drawnAt, elapsedMs, expectedQ, writeAnswerAt } =
        hookAttempt as HookAttempt;

      await matchAndRecordSample({
        aOffset,
        backgroundAttempts,
        bOffset,
        check: "c-lag:eventless",
        drawnAtEpochMs: drawnAt,
        expectedQNull: expectedQ,
        issue,
        logs,
        pageKind,
        pageReads: () => issueReads,
        run: 1,
        writeAnswerAtEpochMs: writeAnswerAt,
      });

      expect(
        (await eventsAfter(host, hostEventsFrom)).map((ev) => ev.id),
        `the eventless writes on ${host} must append no event on it`
      ).toEqual([]);
      expect(
        (await eventsAfter(issue, issueEventsFrom)).map((ev) => ev.id),
        "eventless write and count notice must append no event on the issue"
      ).toEqual([]);
      await assertNoCountEvent(issue, issueEventsFrom);
      expect(await page.evaluate(() => (window as SentinelWindow).__dispatchNoReloadToken)).toBe(
        sentinel
      );
      expect(
        elapsedMs,
        `eventless write for ${issue} (${pageKind}) took ${elapsedMs.toFixed(1)} ms, want <= ${WARM_P90_LIMIT_MS} ms`
      ).toBeLessThanOrEqual(WARM_P90_LIMIT_MS);
    });
  }
}

// ---------------------------------------------------------------------------
// 4. Recovery after B's listener breaks: <= 1 s of B listening again, no reload, no reconnect
// ---------------------------------------------------------------------------

test("recovery after B's listener breaks draws within 1 s of B listening again, with no reload and no reconnect @corpus", async ({
  browser,
  corpus,
  page,
}) => {
  const logs = readAndAssertProcessLogs();
  const issue = LAG_ISSUES[0] ?? "SHAPEA-1";
  const host = corpusHostOf(issue);

  const today = await openIssuePinnedToB(page, issue, "today");
  const todayReads = watchIssueReads(page, issue);
  const newCtx = await browser.newContext();
  let passed = false;
  try {
    const newPage = await newCtx.newPage();
    const newer = await openIssuePinnedToB(newPage, issue, "new");
    const newerReads = watchIssueReads(newPage, issue);
    await waitForProcessBRelayListening(logs.processB);

    const beforeQ = await corpus.queryQNull(issue);
    await expect(today.control).toHaveAccessibleName(`Referenced by (${beforeQ})`);
    await expect(newer.control).toHaveAccessibleName(`Referenced by (${beforeQ})`);

    // Every live socket the proxy has relayed to B so far, open or closed, and those open now,
    // the two pages' among them.
    const socketsBefore = await liveSocketsOnB();
    const openBefore = socketsBefore.filter((s) => s.open);
    expect(openBefore.length).toBeGreaterThanOrEqual(2);

    // The write goes to the host and its count to the issue: each one's newest event before the
    // write is a cursor that every event appended to it since stands after.
    const hostEventsFrom = await newestEventSeq(host);
    const issueEventsFrom = await newestEventSeq(issue);

    const aOffset = logOffset(logs.aPath);
    const bOffset = logOffset(logs.bPath);
    // Each page's own record of its drawing, installed before the write: neither the oracle's
    // read nor this process's locator retries below reach the time it records.
    const drawnName = `Referenced by (${beforeQ + 1})`;
    await watchCountDrawn(page, countControlSelector("today"), drawnName);
    await watchCountDrawn(newPage, countControlSelector("new"), drawnName);

    // Break B's listener: end its relay backend, then wait until Postgres shows none of B's, so
    // the old connection is gone before the count commits. B's listener dials again only after
    // its redial wait (pglisten's RedialBackoff(1): 1 s plus up to 0.5 s), so the write below
    // lands in the break; the wait looks every 50 ms so that it sees the break early in it.
    const killed = await terminateProcessBRelay(logs.processB);
    const terminatedAt = Date.now();
    expect(killed, "must terminate process B's backlink relay backend").toBeGreaterThan(0);
    await expect
      .poll(() => processBRelayListeners(logs.processB), {
        intervals: [50],
        message:
          "process B's backlink relay backend still stood after its termination, or B's relay listened again before this saw the break",
        timeout: 15_000,
      })
      .toBe(0);

    // Write the citing link with no event (writeEventlessCitation): no event of the host or the
    // issue can then make the pages read the issue, so the new count reaches them only through
    // B's relay. B has no listening connection, so the count's notification reaches nobody there,
    // and only the relay's scan after B's next LISTEN finds the count. Whichever pass indexed the
    // comment, its count is such a count.
    await writeEventlessCitation(host, `c-lag recovery citation to dispatch://${issue}.`);
    const writeAnswerAt = Date.now();
    corpus.recordDelta(issue, { comment_block_links: 1, mentions: 1 });
    const expectedQ = await corpus.queryQNull(issue);
    expect(expectedQ, `the recovery's citation moved Q(NULL) of ${issue} from ${beforeQ}`).toBe(
      beforeQ + 1
    );

    const readProcessALog = logReader(logs.aPath, aOffset);
    let stored: StoredLine | undefined;
    await expect
      .poll(
        () => {
          stored = parseStoredLine(readProcessALog(), issue);
          return stored !== undefined;
        },
        { timeout: 15_000 }
      )
      .toBe(true);
    const { committedAtMs } = stored as StoredLine;

    // B listening again: its new relay connection, which starts before its LISTEN. A count that
    // commits after that start may reach B's listener as a notification, and then the scan, the
    // recovery this case tests, is not what delivers it.
    const listeningAgainAt = await waitForProcessBRelayBackendStart(logs.processB);
    expect(
      committedAtMs,
      `${issue}'s count committed at ${new Date(committedAtMs).toISOString()} on A, ${committedAtMs - listeningAgainAt} ms after B's new relay connection started at ${new Date(listeningAgainAt).toISOString()}: the count must commit before B's new relay connection starts, or the run does not test the recovery`
    ).toBeLessThan(listeningAgainAt);

    // The recovery's time runs from B's new connection to both open pages drawing, the later of
    // the two pages' own records. The connection starts before its LISTEN, so this time is never
    // shorter than the time from B listening again.
    await Promise.all([
      expect(today.control).toHaveAccessibleName(drawnName, { timeout: 15_000 }),
      expect(newer.control).toHaveAccessibleName(drawnName, { timeout: 15_000 }),
    ]);
    const drawnAt = Math.max(
      await countDrawnAt(page, drawnName),
      await countDrawnAt(newPage, drawnName)
    );
    const elapsedMs = drawnAt - listeningAgainAt;
    console.log(
      JSON.stringify({
        check: "c-lag:recovery:times",
        committed_at_ms: committedAtMs,
        drawn_at_ms: drawnAt,
        issue,
        listening_again_ms: listeningAgainAt,
        recovery_ms: elapsedMs,
        terminated_at_ms: terminatedAt,
      })
    );
    expect(
      drawnAt,
      `a page drew ${issue}'s count ${listeningAgainAt - drawnAt} ms before B's new relay connection started: a draw before that start means something other than B's relay delivered the count`
    ).toBeGreaterThanOrEqual(listeningAgainAt);

    // Both pages read the same path. read_elapsed_ms is the last matching GET across both pages.
    await matchAndRecordSample({
      aOffset,
      bOffset,
      check: "c-lag:recovery",
      drawnAtEpochMs: drawnAt,
      expectedQNull: expectedQ,
      issue,
      logs,
      pageKind: "both",
      pageReads: () => [...todayReads, ...newerReads],
      run: 1,
      writeAnswerAtEpochMs: writeAnswerAt,
    });

    expect(
      (await eventsAfter(host, hostEventsFrom)).map((ev) => ev.id),
      `the recovery's eventless write on ${host} must append no event on it`
    ).toEqual([]);
    expect(
      (await eventsAfter(issue, issueEventsFrom)).map((ev) => ev.id),
      "the recovery's eventless write and count notice must append no event on the issue"
    ).toEqual([]);
    await assertNoCountEvent(issue, issueEventsFrom);

    // Assert no reload and no browser WebSocket reconnect.
    expect(await page.evaluate(() => (window as SentinelWindow).__dispatchNoReloadToken)).toBe(
      today.sentinel
    );
    expect(await newPage.evaluate(() => (window as SentinelWindow).__dispatchNoReloadToken)).toBe(
      newer.sentinel
    );
    const socketsAfter = await liveSocketsOnB();
    for (const { id } of openBefore) {
      const stillOpen = socketsAfter.find((s) => s.id === id);
      expect(
        stillOpen?.open,
        `live socket ${id} on process B must stay open without reconnect`
      ).toBe(true);
    }
    expect(
      socketsAfter.map((s) => s.id),
      "no new live socket may open on process B during recovery"
    ).toEqual(socketsBefore.map((s) => s.id));
    expect(
      elapsedMs,
      `recovery drew in ${elapsedMs.toFixed(1)} ms after B listened again, want <= ${RECOVERY_LIMIT_MS} ms`
    ).toBeLessThanOrEqual(RECOVERY_LIMIT_MS);
    passed = true;
  } finally {
    // The second context closes whichever step failed.
    await cleanUp(passed, [() => newCtx.close()]);
  }
});

// ---------------------------------------------------------------------------
// 5. Count committed at the LISTEN and scan boundary is drawn
// ---------------------------------------------------------------------------

test("a count at the LISTEN and scan boundary is drawn @corpus", async ({ corpus, page }) => {
  const logs = readAndAssertProcessLogs();
  const issue = LAG_ISSUES[0] ?? "SHAPEA-1";
  const host = corpusHostOf(issue);
  const { control, sentinel } = await openIssuePinnedToB(page, issue, "new");
  const issueReads = watchIssueReads(page, issue);
  await waitForProcessBRelayListening(logs.processB);

  const beforeQ = await corpus.queryQNull(issue);
  await expect(control).toHaveAccessibleName(`Referenced by (${beforeQ})`);

  // The write goes to the host and its count to the issue: each one's newest event before the
  // write is a cursor that every event appended to it since stands after.
  const hostEventsFrom = await newestEventSeq(host);
  const issueEventsFrom = await newestEventSeq(issue);

  const aOffset = logOffset(logs.aPath);
  const bOffset = logOffset(logs.bPath);
  // The page's own record of its drawing, installed before the write, so the sample's drawing
  // part is the page's and not this process's locator retries.
  const drawnName = `Referenced by (${beforeQ + 1})`;
  await watchCountDrawn(page, countControlSelector("new"), drawnName);

  let hold: RelayHold | undefined;
  let passed = false;
  try {
    // Arm PUT /api/v1/_test/backlink-relay-pause {held: true} on process B, then break B's relay
    // backend so its reconnect commits LISTEN and pauses strictly before its scan.
    hold = holdRelayScans();
    const killed = await terminateProcessBRelay(logs.processB);
    expect(killed).toBeGreaterThan(0);

    const holdRes = await hold.armed;
    expect(
      holdRes.status,
      `PUT ${RELAY_PAUSE} held=true failed: ${holdRes.status} ${holdRes.body}`
    ).toBe(204);

    // Commit a new count on process A while process B stands between LISTEN and its scan. The
    // citing link is written with no event (writeEventlessCitation): no event of the host or the
    // issue can then make the page read the issue, so the count reaches it only through B's
    // relay, which sends nothing while its scan is held. Whichever pass indexed the comment, its
    // count is such a count.
    await writeEventlessCitation(
      host,
      `c-lag LISTEN-scan boundary citation to dispatch://${issue}.`
    );
    corpus.recordDelta(issue, { comment_block_links: 1, mentions: 1 });
    const expectedQ = await corpus.queryQNull(issue);
    expect(expectedQ, `the boundary's citation moved Q(NULL) of ${issue} from ${beforeQ}`).toBe(
      beforeQ + 1
    );

    const readProcessALog = logReader(logs.aPath, aOffset);
    await expect
      .poll(() => parseStoredLine(readProcessALog(), issue) !== undefined, { timeout: 15_000 })
      .toBe(true);

    // Let B's held scan proceed and assert the open page draws the boundary count.
    const releaseEpoch = Date.now();
    await hold.release();

    await expect(control).toHaveAccessibleName(drawnName, { timeout: 15_000 });
    const drawnAt = await countDrawnAt(page, drawnName);
    expect(
      drawnAt,
      `the page drew ${issue}'s count ${releaseEpoch - drawnAt} ms before B's held scan was released: a draw before the release means something other than B's relay delivered the count`
    ).toBeGreaterThanOrEqual(releaseEpoch);

    await matchAndRecordSample({
      aOffset,
      bOffset,
      check: "c-lag:boundary",
      drawnAtEpochMs: drawnAt,
      expectedQNull: expectedQ,
      issue,
      logs,
      pageKind: "new",
      pageReads: () => issueReads,
      run: 1,
      writeAnswerAtEpochMs: releaseEpoch,
    });
    expect(
      (await eventsAfter(host, hostEventsFrom)).map((ev) => ev.id),
      `the boundary's eventless write on ${host} must append no event on it`
    ).toEqual([]);
    expect(
      (await eventsAfter(issue, issueEventsFrom)).map((ev) => ev.id),
      "the boundary's eventless write and count notice must append no event on the issue"
    ).toEqual([]);
    await assertNoCountEvent(issue, issueEventsFrom);
    expect(await page.evaluate(() => (window as SentinelWindow).__dispatchNoReloadToken)).toBe(
      sentinel
    );
    passed = true;
  } finally {
    await cleanUp(passed, [
      async () => {
        await hold?.release();
      },
    ]);
  }
});

// ---------------------------------------------------------------------------
// 6. A reader who loses the right during the break gets no notice
// ---------------------------------------------------------------------------

test("a reader who loses the right during the break gets no notice @corpus", async ({
  browser,
  page,
}) => {
  const logs = readAndAssertProcessLogs();

  // Create a project owned by bob (initially public so alice can subscribe), with target + host.
  const projectKey = `PRV${Math.floor(100 + Math.random() * 899)}`;
  await createProject(
    { key: projectKey, name: `Revocation check ${projectKey}` },
    { login: "bob", process: "a" }
  );
  const target = await createIssue(
    { project: projectKey, title: "Revocation target" },
    { login: "bob", process: "a" }
  );
  const host = await createIssue(
    { project: projectKey, title: "Revocation host" },
    { login: "bob", process: "a" }
  );
  // A new issue counts its own spec.md (the base statement's arm over `artifacts`), so the
  // target's count starts at 1 and each citation adds 1.
  expect(await queryQNull(target.key), `${target.key} counts its own spec.md`).toBe(1);
  await createComment(
    host.key,
    { body: `Initial citation to dispatch://${target.key}.` },
    { login: "bob", process: "a" }
  );

  // Wait for A's worker to store count 2 before both readers subscribe.
  await expect.poll(async () => queryQNull(target.key), { timeout: 15_000 }).toBe(2);
  await expect
    .poll(async () => (await readStoredCounts([target.key]))[target.key]?.count, {
      timeout: 15_000,
    })
    .toBe(2);

  // Watch alice's live socket before navigation so frames arriving on the already-open socket
  // after revocation are counted.
  let revoked = false;
  let aliceNoticesAfterRevoke = 0;
  page.on("websocket", (ws) => {
    ws.on("framereceived", (frame) => {
      if (
        revoked &&
        typeof frame.payload === "string" &&
        frame.payload.includes('"backlink_count"') &&
        frame.payload.includes(target.key)
      ) {
        aliceNoticesAfterRevoke++;
      }
    });
  });

  // Open target as alice (will be revoked) and bob (owner, keeps access), both pinned to B.
  const aliceView = await openIssuePinnedToB(page, target.key, "new", "alice");
  const bobCtx = await browser.newContext();
  let hold: RelayHold | undefined;
  let passed = false;
  try {
    const bobPage = await bobCtx.newPage();
    const bobView = await openIssuePinnedToB(bobPage, target.key, "new", "bob");
    await waitForProcessBRelayListening(logs.processB);

    await expect(aliceView.control).toHaveAccessibleName("Referenced by (2)", { timeout: 15_000 });
    await expect(bobView.control).toHaveAccessibleName("Referenced by (2)", { timeout: 15_000 });
    // Pause B's next scan after LISTEN, break B's relay, revoke alice's access by making the
    // project private (owned by bob), then write a second citing comment on process A.
    hold = holdRelayScans();
    expect(await terminateProcessBRelay(logs.processB)).toBeGreaterThan(0);
    expect((await hold.armed).status).toBe(204);

    await sql(`update projects set visibility = 'private' where key = '${projectKey}'`);
    revoked = true;
    const readProcessALog = logReader(logs.aPath, logOffset(logs.aPath));
    const readProcessBLog = logReader(logs.bPath, logOffset(logs.bPath));
    await createComment(
      host.key,
      { body: `Post-revocation citation to dispatch://${target.key}.` },
      { login: "bob", process: "a" }
    );
    await expect
      .poll(() => parseStoredLine(readProcessALog(), target.key) !== undefined, { timeout: 15_000 })
      .toBe(true);

    // Resume B's scan: bob draws 3, while B sends notice to 1 socket (bob alone) and alice gets none.
    await hold.release();

    await expect(bobView.control).toHaveAccessibleName("Referenced by (3)", { timeout: 15_000 });

    const notice = parseNoticeLine(readProcessBLog(), target.key);
    expect(notice, "process B must log the notice sent to bob").toBeDefined();
    expect(
      notice?.sockets,
      "only bob's socket (1) may receive the notice after alice's revocation"
    ).toBe(1);

    // Wait briefly after bob's update to prove no delayed backlink_count notice reaches alice.
    // The check is the notice: B's log names one socket, bob's, and alice's socket carries no
    // backlink_count frame after the revocation. Her page's drawn number is not the measure: the
    // page reads the issue again on its own event feed, and that read answers under the issue
    // read's access rule, not as a notice.
    await sleep(500);
    expect(aliceNoticesAfterRevoke).toBe(0);
    passed = true;
  } finally {
    // B's relay is let go before bob's context closes, whichever step failed.
    await cleanUp(passed, [
      async () => {
        await hold?.release();
      },
      () => bobCtx.close(),
    ]);
  }
});

// ---------------------------------------------------------------------------
// 7. A count held between the page's first read and its subscription is drawn within 1 s of the
//    subscription's first frame
// ---------------------------------------------------------------------------

for (const issue of LAG_ISSUES) {
  for (const pageKind of ["today", "new"] as const) {
    test(`a count held between the first read and the subscription is drawn within 1 s of the first frame — ${issue} (${pageKind}) @corpus`, async ({
      corpus,
      page,
    }) => {
      const logs = readAndAssertProcessLogs();
      const host = corpusHostOf(issue);
      const form = issuePageCountForm(pageKind === "new");
      const holdPath = `/api/v1/_test/backlink-subscribe-hold?issue=${encodeURIComponent(issue)}`;

      // Arm the hold on process B, which serves the page's live socket, before the page opens:
      // the page's subscription of the issue then stands joined to B's relay, before the reads
      // its first frame carries, until the hold is let go.
      const armRes = await sendToProcess("b", "POST", "/api/v1/_test/backlink-subscribe-hold", {
        issue,
      });
      expect(
        armRes.status,
        `POST /api/v1/_test/backlink-subscribe-hold on process B failed: ${armRes.status} ${armRes.body}`
      ).toBe(204);
      let held = true;
      try {
        const firstFrame = await watchFirstCountFrame(page, issue);
        const firstRead = page.waitForResponse((res) =>
          isPageIssueRead(res.request().method(), res.url(), issue, form)
        );
        const { control, sentinel } = await openIssuePinnedToB(page, issue, pageKind);
        const firstReadCount = referencedByCount(await (await firstRead).json());
        await expect
          .poll(() => subscribeHeldOnB(issue), {
            message: `the page's backlink_count subscription of ${issue} never stood at process B's hold`,
            timeout: 15_000,
          })
          .toBe(true);
        // Read, and do not require, B's relay listeners: a build whose count read runs before the
        // registration has no subscription joined to the relay here, and must fail on the held
        // count staying undrawn, not on a listener it never opened.
        const relayListenersBeforeWrite = await processBRelayListeners(logs.processB);

        const beforeQ = await corpus.queryQNull(issue);
        await expect(control).toHaveAccessibleName(`Referenced by (${beforeQ})`);

        // Write the citing link with no event, as the eventless group does
        // (writeEventlessCitation): its links are indexed with zero events appended. No event of
        // the issue can then make the page read it, so the held count can reach the page only
        // through the subscription's first frame. The time here does not run from the write: what
        // this case needs is a count that commits while the subscription stands at its hold, with
        // no event, and a comment the servers' block index reconciliation indexed before the hook
        // did is such a count, so the case goes on whichever pass indexed it. A's log offset is
        // taken before the insert, since that pass may store the count before the hook answers.
        const aOffset = logOffset(logs.aPath);
        await writeEventlessCitation(
          host,
          `c-lag held subscription (${pageKind}) cites dispatch://${issue}.`
        );
        corpus.recordDelta(issue, { comment_block_links: 1, mentions: 1 });
        const expectedQ = await corpus.queryQNull(issue);
        expect(expectedQ).toBe(beforeQ + 1);

        const readProcessALog = logReader(logs.aPath, aOffset);
        let stored: StoredLine | undefined;
        await expect
          .poll(
            () => {
              stored = parseStoredLine(readProcessALog(), issue);
              return stored !== undefined;
            },
            { timeout: 15_000 }
          )
          .toBe(true);
        const s = stored as StoredLine;
        expect(s.process, "stored line must name process A").toBe(logs.processA);

        // The count is stored while the subscription stands at the hold. The page must still show
        // its first read's count and have had no first frame: a count it drew before the frame
        // reached it some other way, and such a run measures no first frame.
        expect(
          await firstFrame(),
          `the held subscription of ${issue} sent its first frame before its release`
        ).toBeUndefined();
        expect(
          await control.getAttribute("aria-label"),
          `the page drew ${issue}'s count before its subscription's first frame, so this run measures no first frame`
        ).toBe(`Referenced by (${beforeQ})`);

        const drawnName = `Referenced by (${expectedQ})`;
        await watchCountDrawn(page, countControlSelector(pageKind), drawnName);
        const releasedAt = Date.now();
        const releaseRes = await sendToProcess("b", "DELETE", holdPath);
        held = false;
        expect(
          releaseRes.status,
          `DELETE ${holdPath} on process B failed: ${releaseRes.status} ${releaseRes.body}`
        ).toBe(204);

        // No write follows the release: the page draws the held count from its first frame. The
        // frame's delivery and the drawing are both the page's own records, on its one clock.
        await expect(control).toHaveAccessibleName(drawnName, { timeout: 15_000 });
        await expect
          .poll(async () => (await firstFrame()) !== undefined, {
            message: `the page's live socket received no first backlink_count frame of ${issue}`,
            timeout: 15_000,
          })
          .toBe(true);
        const frame = (await firstFrame()) as FirstCountFrame;
        const drawnAt = await countDrawnAt(page, drawnName);
        const drawnAfterFrameMs = drawnAt - frame.atMs;

        console.log(
          JSON.stringify({
            check: "c-lag:held-subscribe",
            committed_at_ms: s.committedAtMs,
            drawn_after_first_frame_ms: drawnAfterFrameMs,
            drawn_at_ms: drawnAt,
            expected_q_null: expectedQ,
            first_frame_after_release_ms: frame.atMs - releasedAt,
            first_frame_at_ms: frame.atMs,
            first_frame_count: frame.count,
            first_read_count: firstReadCount,
            generation: s.generation,
            issue,
            page: pageKind,
            process_a: s.process,
            process_b: logs.processB,
            relay_listeners_before_write: relayListenersBeforeWrite,
            released_at_ms: releasedAt,
          })
        );
        expect(await page.evaluate(() => (window as SentinelWindow).__dispatchNoReloadToken)).toBe(
          sentinel
        );
        expect(
          drawnAfterFrameMs,
          `${issue} (${pageKind}) drew the held count ${drawnAfterFrameMs} ms after its subscription's first frame, want <= ${FIRST_FRAME_DRAW_LIMIT_MS} ms`
        ).toBeLessThanOrEqual(FIRST_FRAME_DRAW_LIMIT_MS);
      } finally {
        // A run that failed before the release leaves no subscription held on process B.
        if (held) await sendToProcess("b", "DELETE", holdPath);
      }
    });
  }
}

// ---------------------------------------------------------------------------
// 8. The first load of an issue whose stored count does not move reads the issue once
// ---------------------------------------------------------------------------

for (const issue of LAG_ISSUES) {
  for (const pageKind of ["today", "new"] as const) {
    test(`the first load of an unmoved count reads the issue once — ${issue} (${pageKind}) @corpus`, async ({
      page,
    }) => {
      readAndAssertProcessLogs();
      const form = issuePageCountForm(pageKind === "new");
      const storedBefore = (await readStoredCounts([issue]))[issue];

      // Both watches start before the page opens, so the load's first read and its socket's first
      // frame are in them. No write is made.
      const firstFrame = await watchFirstCountFrame(page, issue);
      const requests = watchApiRequests(page);
      const { control, sentinel } = await openIssuePinnedToB(page, issue, pageKind);
      await expect
        .poll(async () => (await firstFrame()) !== undefined, {
          message: `the page's live socket received no first backlink_count frame of ${issue}`,
          timeout: 15_000,
        })
        .toBe(true);
      await expectLoadSettled(
        requests,
        FIRST_LOAD_QUIET_MS,
        `the page never went quiet after the first frame of ${issue}`
      );

      const frame = (await firstFrame()) as FirstCountFrame;
      // Every GET of exactly the issue's path the load sent, in whatever count form or none, so a
      // stray read in another form, or in none, is one more read of the issue.
      const issueReads = requests.requests.filter(
        (request) =>
          request.method === "GET" &&
          new URL(request.path, baseUrl).pathname === `/api/v1/issues/${issue}`
      );
      const reads = issueReads.length;
      const storedAfter = (await readStoredCounts([issue]))[issue];
      console.log(
        JSON.stringify({
          check: "c-lag:first-load-reads",
          first_frame_count: frame.count,
          issue,
          page: pageKind,
          reads,
        })
      );

      expect(
        storedAfter,
        `${issue}'s stored count moved during the load, so the load is no load of an unmoved count`
      ).toEqual(storedBefore);
      expect(
        reads,
        `the first load of ${issue} (${pageKind}) sent ${reads} GET /api/v1/issues/${issue} (${JSON.stringify(issueReads.map((request) => request.path))}), want 1; the first frame carried ${JSON.stringify(frame.count)} and the control names ${JSON.stringify(await control.getAttribute("aria-label"))}`
      ).toBe(1);
      expect(
        issueReads.map((request) =>
          new URL(request.path, baseUrl).searchParams.get("referenced_by_count")
        ),
        `the first load of ${issue} (${pageKind}) read the issue in another count form than referenced_by_count=${form}`
      ).toEqual([form]);
      expect(await page.evaluate(() => (window as SentinelWindow).__dispatchNoReloadToken)).toBe(
        sentinel
      );
    });
  }
}

// ---------------------------------------------------------------------------
// 9. A reader who may not read the issue gets no frame of it
// ---------------------------------------------------------------------------

// SLOW(>=2s): it waits for A's worker to store a new issue's count, opens the issue in two
// contexts and waits for B's notice of a counted write.
test("a reader who may not read the issue gets no frame of it @corpus", async ({
  browser,
  page,
}) => {
  const logs = readAndAssertProcessLogs();

  // A project of bob's that is private before any reader opens it and names nobody on its access
  // list, so by the project access rule alice, a full member who is not its owner, does not see
  // it (accessrule.PersonSeesProjectSQL).
  const projectKey = `OUT${Math.floor(100 + Math.random() * 899)}`;
  await createProject(
    { key: projectKey, name: `Outside reader check ${projectKey}` },
    { login: "bob", process: "a" }
  );
  await sql(`update projects set visibility = 'private' where key = '${projectKey}'`);
  expect(
    (
      await sql(
        `select p.visibility || '|' || p.owner || '|' || case when exists (
           select 1 from project_access a where a.project_key = p.key) then 'listed' else 'unlisted' end
         from projects p where p.key = '${projectKey}'`
      )
    ).trim(),
    `${projectKey} must be private, owned by bob and name nobody on its access list`
  ).toBe("private|bob|unlisted");
  const target = await createIssue(
    { project: projectKey, title: "Outside reader target" },
    { login: "bob", process: "a" }
  );
  const host = await createIssue(
    { project: projectKey, title: "Outside reader host" },
    { login: "bob", process: "a" }
  );
  // A new issue counts its own spec.md (the base statement's arm over `artifacts`).
  expect(await queryQNull(target.key), `${target.key} counts its own spec.md`).toBe(1);
  await expect
    .poll(async () => (await readStoredCounts([target.key]))[target.key]?.count, {
      timeout: 15_000,
    })
    .toBe(1);

  const insider = await openIssuePinnedToB(page, target.key, "today", "bob");
  await waitForProcessBRelayListening(logs.processB);
  await expect(insider.control).toHaveAccessibleName("Referenced by (1)");

  const outsiderCtx = await browser.newContext();
  let passed = false;
  try {
    const outsiderPage = await outsiderCtx.newPage();
    const outsider = watchLiveFrames(outsiderPage);
    await signInPinnedToB(outsiderCtx, "alice");
    await outsiderPage.goto(`/issues/${target.key}`);

    // The page subscribes to the issue's backlink_count view whatever its read answered. B's
    // answer to that subscription comes before the write, so the write's notice meets the
    // subscription standing or refused, never on its way.
    let sub: string | undefined;
    await expect
      .poll(
        () => {
          sub = outsider.sent.find(
            (frame) =>
              frame.type === "subscribe" &&
              frame.view.kind === "backlink_count" &&
              frame.view.issue === target.key
          )?.sub;
          return sub;
        },
        {
          message: `alice's page sent no backlink_count subscription of ${target.key}`,
          timeout: 15_000,
        }
      )
      .toBeDefined();
    await expect
      .poll(() => outsider.received.some((frame) => "sub" in frame && frame.sub === sub), {
        message: `B never answered alice's backlink_count subscription of ${target.key}`,
        timeout: 15_000,
      })
      .toBe(true);

    const readProcessBLog = logReader(logs.bPath, logOffset(logs.bPath));
    await createComment(
      host.key,
      { body: `Outside reader citation to dispatch://${target.key}.` },
      { login: "bob", process: "a" }
    );
    await expect(insider.control).toHaveAccessibleName("Referenced by (2)", { timeout: 15_000 });
    let notice: NoticeLine | undefined;
    await expect
      .poll(
        () => {
          notice = parseNoticeLine(readProcessBLog(), target.key);
          return notice !== undefined;
        },
        {
          message: `process B logged no notice of ${target.key}'s count`,
          timeout: 15_000,
        }
      )
      .toBe(true);

    // B logs the notice once it has handed each subscription its frame, before the sockets send
    // them: the absence is read once alice's page has had half a second more to receive one.
    await sleep(500);
    expect(
      outsider.received.filter(
        (frame) => frame.type === "backlink_count" && frame.issue === target.key
      ),
      `alice's page, outside ${projectKey}, must receive no backlink_count frame of ${target.key}`
    ).toEqual([]);
    expect(
      outsider.received.filter((frame) => "sub" in frame && frame.sub === sub),
      `B must refuse alice's backlink_count subscription of ${target.key} as an issue that does not exist`
    ).toEqual([{ code: "NOT_FOUND", message: "not found", sub, type: "error" }]);
    expect(notice?.sockets, "only bob's socket may receive the notice").toBe(1);
    passed = true;
  } finally {
    await cleanUp(passed, [() => outsiderCtx.close()]);
  }
});

// ---------------------------------------------------------------------------
// 10. Each process writes the queue line once in each of 10 minutes
// ---------------------------------------------------------------------------

/** The queue line as the queue-age alert reads it, word for word: the form
 *  `TestTheQueueLineIsTheFormTheAlertReads` holds the reporter to
 *  (packages/envoy/internal/dispatch/refs/backlink_report_test.go). */
const QUEUE_LINE_FORM =
  /^time=(\S+) level=INFO msg="dispatch: backlink count queue" definition=([0-9a-f]{64}) oldest_mark_age_ms=([0-9]+) issue_marks=([0-9]+) marks_untaken=([0-9]+)$/;
const QUEUE_LINE_MESSAGE = 'msg="dispatch: backlink count queue"';
const QUEUE_MINUTES = 10;
const MINUTE_MS = 60_000;
// Longer than two periods of the reporter (`refs.BacklinkReportTick`), so a reporter that writes
// every two minutes fails on the minutes that hold no line, not on this wait.
const QUEUE_FIRST_LINE_TIMEOUT_MS = 3 * MINUTE_MS;
// How long after its `time=` a line may take to reach the log file the harness copies it into.
const QUEUE_LINE_WRITE_MS = 2_000;
const QUEUE_CASE_TIMEOUT_MS = QUEUE_FIRST_LINE_TIMEOUT_MS + (QUEUE_MINUTES + 3) * MINUTE_MS;

interface QueueLine {
  readonly atMs: number;
  readonly definition: string;
  readonly oldestMarkAgeMs: number;
}

/** Every queue line in `logSlice`, each held to the form the alert reads: a line that carries
 *  the queue line's message in any other form is one the alert does not read. */
function parseQueueLines(logSlice: string, label: string): QueueLine[] {
  const lines: QueueLine[] = [];
  for (const line of logSlice.split("\n")) {
    if (!line.includes(QUEUE_LINE_MESSAGE)) continue;
    const match = QUEUE_LINE_FORM.exec(line);
    if (match === null) {
      throw new Error(
        `process ${label} wrote a queue line the alert does not read (${QUEUE_LINE_FORM}): ${line}`
      );
    }
    lines.push({
      atMs: Date.parse(match[1] ?? ""),
      definition: match[2] ?? "",
      oldestMarkAgeMs: Number(match[3]),
    });
  }
  return lines;
}

// SLOW(>=2s): it reads both processes' logs through 10 minutes and the minute before them.
test("each process writes the queue line once in each of 10 minutes @corpus", async ({ page }) => {
  test.setTimeout(QUEUE_CASE_TIMEOUT_MS);
  const logs = readAndAssertProcessLogs();
  // The processes report while a page of a large issue is open on B, as in the check's other
  // cases.
  await openIssuePinnedToB(page, LAG_ISSUES[0] ?? "SHAPEA-1", "today");
  const processes = [
    { id: logs.processA, label: "A", read: logReader(logs.aPath, logOffset(logs.aPath)) },
    { id: logs.processB, label: "B", read: logReader(logs.bPath, logOffset(logs.bPath)) },
  ];

  // Each process's minutes start half a minute after its first line from here on, half a period
  // from its report's tick: the report's own time, which moves each line a little after its
  // tick, then never carries a line across the edge of a minute.
  const firstLineAt = new Map<string, number>();
  await expect
    .poll(
      () => {
        for (const { label, read } of processes) {
          const [first] = parseQueueLines(read(), label);
          if (first !== undefined && !firstLineAt.has(label)) firstLineAt.set(label, first.atMs);
        }
        return processes.filter(({ label }) => !firstLineAt.has(label)).map(({ label }) => label);
      },
      {
        intervals: [1_000],
        message: `each process must write a queue line within ${QUEUE_FIRST_LINE_TIMEOUT_MS / MINUTE_MS} minutes of the case's start`,
        timeout: QUEUE_FIRST_LINE_TIMEOUT_MS,
      }
    )
    .toEqual([]);
  const timed = processes.map((logged) => {
    const firstAt = firstLineAt.get(logged.label) as number;
    return { ...logged, firstAt, minutesFrom: firstAt + MINUTE_MS / 2 };
  });
  const lastMinuteEnd = Math.max(
    ...timed.map(({ minutesFrom }) => minutesFrom + QUEUE_MINUTES * MINUTE_MS)
  );
  // The claim is a span of time, so the case spends it: it reads the logs once the last minute
  // of both processes has ended and a line written at that end has reached its log.
  await sleep(Math.max(0, lastMinuteEnd + QUEUE_LINE_WRITE_MS - Date.now()));

  const missed: string[] = [];
  for (const { firstAt, id, label, minutesFrom, read } of timed) {
    const lines = parseQueueLines(read(), label);
    const minutes = Array.from({ length: QUEUE_MINUTES }, (_, minute) => {
      const from = minutesFrom + minute * MINUTE_MS;
      const held = lines.filter(({ atMs }) => atMs >= from && atMs < from + MINUTE_MS);
      return {
        definitions: [...new Set(held.map(({ definition }) => definition))],
        from: new Date(from).toISOString(),
        lines: held.length,
        oldest_mark_age_ms: held.map(({ oldestMarkAgeMs }) => oldestMarkAgeMs),
      };
    });
    console.log(
      JSON.stringify({
        check: "c-lag:queue-lines",
        first_line_at: new Date(firstAt).toISOString(),
        label,
        minutes,
        process: id,
      })
    );
    minutes.forEach(({ from, lines: held }, minute) => {
      if (held !== 1) {
        missed.push(`process ${label} (${id}), minute ${minute + 1} from ${from}: ${held} lines`);
      }
    });
  }
  expect(
    missed,
    `each process must write the queue line once in each of its ${QUEUE_MINUTES} minutes`
  ).toEqual([]);
});
