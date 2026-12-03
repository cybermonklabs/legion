/**
 * Browser checks for `c-lag` (plan section 11): two Dispatch processes of the head over one
 * Postgres seeded with the corpus, with `DISPATCH_E2E_B_ENV=DISPATCH_TEST_BACKLINK_WORKER=0` so
 * the background worker runs on process A alone while the open pages and their live sockets are
 * pinned to process B and writes are pinned to process A.
 *
 * Every row carries `@corpus`, imports `test` from `./corpus-test` (no database reset), skips
 * unless `DISPATCH_E2E_CORPUS=1`, and carries a distinct group title so `--grep '<group title>'`
 * selects exactly one group.
 */

import { execFile } from "node:child_process";
import { closeSync, existsSync, openSync, readFileSync, readSync, statSync } from "node:fs";
import http from "node:http";
import { join } from "node:path";
import { StringDecoder } from "node:string_decoder";
import { setTimeout as sleep } from "node:timers/promises";
import { promisify } from "node:util";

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
import {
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
import { resetSession, sql } from "./psql";
import type { ProxiedSocket } from "./round-robin-proxy";

const execFileAsync = promisify(execFile);

const LAG_ISSUES = CORPUS_ISSUES.slice(0, 3);
const WARM_RUNS = 10;
const COLD_RUNS = 3;
const WARM_P90_LIMIT_MS = 1_000;
const COLD_RUN_LIMIT_MS = 6_000;
const RECOVERY_LIMIT_MS = 1_000;

interface SentinelWindow extends Window {
  __dispatchNoReloadToken?: string;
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

function logOffset(path: string): number {
  return readFileSync(path, "utf8").length;
}

function logField(line: string, name: string): string {
  const m = new RegExp(`\\b${name}=(?:"([^"]+)"|([^\\s]+))`).exec(line);
  return m?.[1] ?? m?.[2] ?? "";
}

function parseStoredLine(logSlice: string, issue: string): StoredLine | undefined {
  const lines = logSlice
    .split("\n")
    .filter(
      (line) =>
        line.includes('msg="dispatch: backlink count stored"') && line.includes(`issue=${issue}`)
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
        line.includes('msg="dispatch: backlink count notice"') && line.includes(`issue=${issue}`)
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

/** The elapsed_ms of the page's read of `issue` that drew the new count: of the access-log lines
 *  of a GET of the issue itself whose read started at or after the count's commit on A
 *  (`committedAtMs`) and ended by the moment the page showed the count (`drawnAtMs`), the one
 *  that ended last. A read's start is its line's time less its elapsed_ms. The access log writes
 *  the path without its query, so the read is told from the issue's other routes by its exact
 *  path; and it writes the line when the read ends, while B writes its notice line, and takes the
 *  notice's `at`, after it sent the frames, so a fast read can end before the notice line and even
 *  start before its `at`: the read is found by its times, not by the notice. A takes the commit's
 *  time after the commit returns, so a read may start up to 50 ms before it; 1 ms of slack covers
 *  the end's rounding. */
function parseReadElapsedMs(
  logSlice: string,
  issue: string,
  committedAtMs: number,
  drawnAtMs: number
): number | undefined {
  const path = new RegExp(`\\bpath=/api/v1/issues/${issue}(?:\\s|$)`);
  let latestEndMs = Number.NEGATIVE_INFINITY;
  let latestElapsedMs: number | undefined;
  let start = 0;
  while (start < logSlice.length) {
    const newline = logSlice.indexOf("\n", start);
    const end = newline === -1 ? logSlice.length : newline;
    const line = logSlice.slice(start, end);
    start = end + 1;
    if (!line.includes("method=GET") || !path.test(line)) continue;

    const elapsedMs = Number.parseInt(logField(line, "elapsed_ms"), 10);
    const endedAtMs = Date.parse(logField(line, "time"));
    if (
      Number.isFinite(elapsedMs) &&
      endedAtMs - elapsedMs >= committedAtMs - 50 &&
      endedAtMs <= drawnAtMs + 1 &&
      endedAtMs > latestEndMs
    ) {
      latestEndMs = endedAtMs;
      latestElapsedMs = elapsedMs;
    }
  }
  return latestElapsedMs;
}

/** Sends an HTTP request directly to process A or B (bypassing the round-robin proxy's `/_test/`
 *  broadcast) with the proxy's `Host` header so the dev sign-in host fence admits it. */
function sendToProcess(
  target: DispatchProcess,
  method: "DELETE" | "GET" | "POST" | "PUT",
  path: string,
  body?: unknown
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

/** Pins `page`'s browser context to process B (HTTP and live WebSocket alike) and opens `issue`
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
  const origin = new URL(baseUrl);
  await page.context().addCookies([
    {
      domain: origin.hostname,
      name: processPinCookie,
      path: "/",
      value: "b",
    },
  ]);
  const signInRes = await page.context().request.get(devSignInPath(login), { maxRedirects: 0 });
  if (signInRes.status() !== 302) {
    throw devSignInError(login, signInRes.status(), await signInRes.text());
  }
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
  const selector =
    pageKind === "new"
      ? '[data-referenced-by-control="margin"]'
      : '[data-referenced-by-control="pill"]';
  const control = page.locator(selector);
  await expect(control).toBeVisible();
  return { control, sentinel };
}

/** Reads `/_proxy/sockets` from the round-robin proxy. */
async function readProxySockets(): Promise<ProxiedSocket[]> {
  const res = await fetch(`${baseUrl}/_proxy/sockets`);
  expect(res.status, "GET /_proxy/sockets must answer 200").toBe(200);
  return (await res.json()) as ProxiedSocket[];
}

/** Asserts that `issue`'s event log contains no event whose kind names a backlink count. */
async function assertNoCountEvent(issue: string): Promise<void> {
  const events = await getIssueEvents(issue, { limit: 200 }, { process: "a" });
  const countEvents = events.filter((ev) => /backlink|referenced_by/i.test(ev.type));
  expect(
    countEvents.map((ev) => ev.type),
    `${issue}'s event log must hold no entry for the backlink count`
  ).toEqual([]);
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

/** Waits until process B has an active `dispatch-backlink-relay <processB>` backend listening. */
async function waitForProcessBRelayListening(processB: string): Promise<number> {
  const appName = `dispatch-backlink-relay ${processB}`;
  await expect
    .poll(
      async () => {
        const raw = (
          await sql(
            `select count(*)::int from pg_stat_activity
             where datname = current_database()
               and application_name = '${appName.replace(/'/g, "''")}'`
          )
        ).trim();
        return Number.parseInt(raw, 10) || 0;
      },
      { timeout: 15_000 }
    )
    .toBeGreaterThan(0);
  return Date.now();
}

/** Matches one timed sample to A's `backlink count stored` line and B's `backlink count notice`
 *  line, failing if either is absent or names the wrong process, and logs the full split. */
async function matchAndRecordSample(params: {
  readonly aOffset: number;
  readonly bOffset: number;
  readonly check: string;
  readonly drawnAtEpochMs: number;
  readonly expectedQNull: number;
  readonly issue: string;
  readonly logs: ProcessLogs;
  readonly pageKind: IssuePageKind | "both";
  readonly run: number;
  readonly writeAnswerAtEpochMs: number;
}): Promise<void> {
  let stored: StoredLine | undefined;
  let notice: NoticeLine | undefined;
  let bOffset = params.bOffset;
  let bSlice = "";
  const decoder = new StringDecoder("utf8");
  const readProcessBLog = (): string => {
    const size = statSync(params.logs.bPath).size;
    if (size <= bOffset) return bSlice;

    const fd = openSync(params.logs.bPath, "r");
    try {
      const bytes = Buffer.alloc(size - bOffset);
      let filled = 0;
      while (filled < bytes.length) {
        const read = readSync(fd, bytes, filled, bytes.length - filled, bOffset + filled);
        if (read === 0) break;
        filled += read;
      }
      bOffset += filled;
      bSlice += decoder.write(bytes.subarray(0, filled));
    } finally {
      closeSync(fd);
    }
    return bSlice;
  };

  await expect
    .poll(
      () => {
        const aSlice = readFileSync(params.logs.aPath, "utf8").slice(params.aOffset);
        stored = parseStoredLine(aSlice, params.issue);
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

  const readElapsedMs =
    parseReadElapsedMs(
      readProcessBLog(),
      params.issue,
      (stored as StoredLine).committedAtMs,
      params.drawnAtEpochMs
    ) ?? null;

  const s = stored as StoredLine;
  const n = notice as NoticeLine;
  const totalMs = Math.max(0, params.drawnAtEpochMs - params.writeAnswerAtEpochMs);
  console.log(
    JSON.stringify({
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
      read_elapsed_ms: readElapsedMs,
      run: params.run,
      wait_for_worker_ms: Math.max(0, s.claimedAtMs - params.writeAnswerAtEpochMs),
      worker_start_ms: Math.max(0, s.claimedAtMs - s.oldestMarkAtMs),
    })
  );
  // The record splits each run's time into the wait for the worker, the worker's start, the
  // count, the notice, the read and the drawing (Verification c-lag): a run for which process B
  // logged no read of the issue by the page measured no read.
  expect(
    readElapsedMs,
    `run ${params.run} of ${params.issue} (${params.pageKind}): process B's log holds no access-log line of a GET of the issue that started at or after the count's commit on A and ended by the time the page drew the count, so the record has no read time`
  ).not.toBeNull();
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
      await waitForProcessBRelayListening(logs.processB);

      const initialQ = await corpus.queryQNull(issue);
      await expect(control).toHaveAccessibleName(`Referenced by (${initialQ})`);

      const elapsedList: number[] = [];
      for (let run = 1; run <= WARM_RUNS; run++) {
        if (run > 1) {
          await corpus.verify();
        }
        const aOffset = logOffset(logs.aPath);
        const bOffset = statSync(logs.bPath).size;

        await createComment(
          host,
          { body: `c-lag warm run ${run} (${pageKind}) citing dispatch://${issue}.` },
          { process: "a" }
        );
        const writeAnswerAt = Date.now();
        const started = performance.now();
        corpus.recordDelta(issue, { comment_block_links: 1, mentions: 1 });
        const expectedQ = await corpus.queryQNull(issue);

        await expect(control).toHaveAccessibleName(`Referenced by (${expectedQ})`, {
          timeout: 15_000,
        });
        const elapsedMs = performance.now() - started;
        const drawnAt = Date.now();
        elapsedList.push(elapsedMs);

        await matchAndRecordSample({
          aOffset,
          bOffset,
          check: "c-lag:warm",
          drawnAtEpochMs: drawnAt,
          expectedQNull: expectedQ,
          issue,
          logs,
          pageKind,
          run,
          writeAnswerAtEpochMs: writeAnswerAt,
        });
        await assertNoCountEvent(issue);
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
      await waitForProcessBRelayListening(logs.processB);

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
        const bOffset = statSync(logs.bPath).size;

        await createComment(
          host,
          { body: `c-lag cold run ${run} (${pageKind}) citing dispatch://${issue}.` },
          { process: "a" }
        );
        const writeAnswerAt = Date.now();
        const started = performance.now();
        corpus.recordDelta(issue, { comment_block_links: 1, mentions: 1 });
        const expectedQ = await corpus.queryQNull(issue);

        await expect(control).toHaveAccessibleName(`Referenced by (${expectedQ})`, {
          timeout: 30_000,
        });
        const elapsedMs = performance.now() - started;
        const drawnAt = Date.now();

        await matchAndRecordSample({
          aOffset,
          bOffset,
          check: "c-lag:cold",
          drawnAtEpochMs: drawnAt,
          expectedQNull: expectedQ,
          issue,
          logs,
          pageKind,
          run,
          writeAnswerAtEpochMs: writeAnswerAt,
        });
        await assertNoCountEvent(issue);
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
      await waitForProcessBRelayListening(logs.processB);

      const beforeQ = await corpus.queryQNull(issue);
      await expect(control).toHaveAccessibleName(`Referenced by (${beforeQ})`);

      const eventsBefore = await getIssueEvents(issue, { limit: 50 }, { process: "a" });

      // Insert a comment row directly and queue it in block_grammar_owed with no event and no
      // refs yet; calling POST /api/v1/_test/reindex-owed on process A then indexes its links
      // with zero events appended.
      const commentId = (
        await sql(
          `with inserted as (
             insert into comments (issue_key, author, body)
             values ('${host}', '{"kind":"user","id":"alice"}'::jsonb, 'Eventless reindex cites dispatch://${issue}.')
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

      const aOffset = logOffset(logs.aPath);
      const bOffset = statSync(logs.bPath).size;

      const hookRes = await sendToProcess("a", "POST", "/api/v1/_test/reindex-owed");
      expect(
        hookRes.status,
        `POST /api/v1/_test/reindex-owed on process A failed: ${hookRes.status} ${hookRes.body}`
      ).toBe(204);
      const writeAnswerAt = Date.now();
      const started = performance.now();
      corpus.recordDelta(issue, { comment_block_links: 1, mentions: 1 });
      const expectedQ = await corpus.queryQNull(issue);
      expect(expectedQ).toBe(beforeQ + 1);

      await expect(control).toHaveAccessibleName(`Referenced by (${expectedQ})`, {
        timeout: 15_000,
      });
      const elapsedMs = performance.now() - started;
      const drawnAt = Date.now();

      await matchAndRecordSample({
        aOffset,
        bOffset,
        check: "c-lag:eventless",
        drawnAtEpochMs: drawnAt,
        expectedQNull: expectedQ,
        issue,
        logs,
        pageKind,
        run: 1,
        writeAnswerAtEpochMs: writeAnswerAt,
      });

      const eventsAfter = await getIssueEvents(issue, { limit: 50 }, { process: "a" });
      expect(
        eventsAfter.length,
        "eventless write and count notice must append no event on the issue"
      ).toBe(eventsBefore.length);
      await assertNoCountEvent(issue);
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
  const newCtx = await browser.newContext();
  try {
    const newPage = await newCtx.newPage();
    const newer = await openIssuePinnedToB(newPage, issue, "new");
    await waitForProcessBRelayListening(logs.processB);

    const beforeQ = await corpus.queryQNull(issue);
    await expect(today.control).toHaveAccessibleName(`Referenced by (${beforeQ})`);
    await expect(newer.control).toHaveAccessibleName(`Referenced by (${beforeQ})`);

    const socketsBefore = (await readProxySockets()).filter(
      (s) => s.path.startsWith("/ws/live") && s.upstream === "b" && s.open
    );
    expect(socketsBefore.length).toBeGreaterThanOrEqual(2);
    const socketIdsBefore = socketsBefore.map((s) => s.id);

    const aOffset = logOffset(logs.aPath);
    const bOffset = statSync(logs.bPath).size;

    // Pause B's next scan after LISTEN so we guarantee the write commits while B's listener is
    // severed, then terminate B's relay backend in pg_stat_activity.
    const armPause = sendToProcess("b", "PUT", "/api/v1/_test/backlink-relay-pause", {
      held: true,
    });
    const killed = await terminateProcessBRelay(logs.processB);
    expect(killed, "must terminate process B's backlink relay backend").toBeGreaterThan(0);

    // Wait for B's relay to reconnect (LISTEN committed) and pause right before scan.
    const armedRes = await armPause;
    expect(
      armedRes.status,
      `PUT /api/v1/_test/backlink-relay-pause held=true failed: ${armedRes.status} ${armedRes.body}`
    ).toBe(204);

    // Post a citing comment on process A while B is paused at the break, and wait for A to store.
    await createComment(
      host,
      { body: `c-lag recovery citation to dispatch://${issue}.` },
      { process: "a" }
    );
    corpus.recordDelta(issue, { comment_block_links: 1, mentions: 1 });
    const expectedQ = await corpus.queryQNull(issue);

    await expect
      .poll(
        () => parseStoredLine(readFileSync(logs.aPath, "utf8").slice(aOffset), issue) !== undefined,
        { timeout: 15_000 }
      )
      .toBe(true);

    // Release B's relay scan: time from B listening/scanning again to both open pages drawing.
    const resumeAt = performance.now();
    const resumeEpoch = Date.now();
    const releaseRes = await sendToProcess("b", "PUT", "/api/v1/_test/backlink-relay-pause", {
      held: false,
    });
    expect(
      releaseRes.status,
      `PUT /api/v1/_test/backlink-relay-pause held=false failed: ${releaseRes.status} ${releaseRes.body}`
    ).toBe(204);

    await Promise.all([
      expect(today.control).toHaveAccessibleName(`Referenced by (${expectedQ})`, {
        timeout: 15_000,
      }),
      expect(newer.control).toHaveAccessibleName(`Referenced by (${expectedQ})`, {
        timeout: 15_000,
      }),
    ]);
    const elapsedMs = performance.now() - resumeAt;
    const drawnAt = Date.now();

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
      run: 1,
      writeAnswerAtEpochMs: resumeEpoch,
    });

    // Assert no reload and no browser WebSocket reconnect.
    expect(await page.evaluate(() => (window as SentinelWindow).__dispatchNoReloadToken)).toBe(
      today.sentinel
    );
    expect(await newPage.evaluate(() => (window as SentinelWindow).__dispatchNoReloadToken)).toBe(
      newer.sentinel
    );
    const socketsAfter = (await readProxySockets()).filter(
      (s) => s.path.startsWith("/ws/live") && s.upstream === "b"
    );
    for (const id of socketIdsBefore) {
      const stillOpen = socketsAfter.find((s) => s.id === id);
      expect(
        stillOpen?.open,
        `live socket ${id} on process B must stay open without reconnect`
      ).toBe(true);
    }
    expect(socketsAfter.length, "no new live socket may open on process B during recovery").toBe(
      socketsBefore.length
    );
    expect(
      elapsedMs,
      `recovery drew in ${elapsedMs.toFixed(1)} ms after B listened again, want <= ${RECOVERY_LIMIT_MS} ms`
    ).toBeLessThanOrEqual(RECOVERY_LIMIT_MS);
  } finally {
    await newCtx.close();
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
  await waitForProcessBRelayListening(logs.processB);

  const beforeQ = await corpus.queryQNull(issue);
  await expect(control).toHaveAccessibleName(`Referenced by (${beforeQ})`);

  const aOffset = logOffset(logs.aPath);
  const bOffset = statSync(logs.bPath).size;

  // Arm PUT /api/v1/_test/backlink-relay-pause {held: true} on process B, then break B's relay
  // backend so its reconnect commits LISTEN and pauses strictly before its scan.
  const holdPromise = sendToProcess("b", "PUT", "/api/v1/_test/backlink-relay-pause", {
    held: true,
  });
  const killed = await terminateProcessBRelay(logs.processB);
  expect(killed).toBeGreaterThan(0);

  const holdRes = await holdPromise;
  expect(
    holdRes.status,
    `PUT /api/v1/_test/backlink-relay-pause held=true failed: ${holdRes.status} ${holdRes.body}`
  ).toBe(204);

  // Commit a new count on process A while process B stands between LISTEN and its scan.
  await createComment(
    host,
    { body: `c-lag LISTEN-scan boundary citation to dispatch://${issue}.` },
    { process: "a" }
  );
  corpus.recordDelta(issue, { comment_block_links: 1, mentions: 1 });
  const expectedQ = await corpus.queryQNull(issue);

  await expect
    .poll(
      () => parseStoredLine(readFileSync(logs.aPath, "utf8").slice(aOffset), issue) !== undefined,
      { timeout: 15_000 }
    )
    .toBe(true);

  // Let B's held scan proceed and assert the open page draws the boundary count.
  const releaseEpoch = Date.now();
  const releaseRes = await sendToProcess("b", "PUT", "/api/v1/_test/backlink-relay-pause", {
    held: false,
  });
  expect(
    releaseRes.status,
    `PUT /api/v1/_test/backlink-relay-pause held=false failed: ${releaseRes.status} ${releaseRes.body}`
  ).toBe(204);

  await expect(control).toHaveAccessibleName(`Referenced by (${expectedQ})`, { timeout: 15_000 });
  const drawnAt = Date.now();

  await matchAndRecordSample({
    aOffset,
    bOffset,
    check: "c-lag:boundary",
    drawnAtEpochMs: drawnAt,
    expectedQNull: expectedQ,
    issue,
    logs,
    pageKind: "new",
    run: 1,
    writeAnswerAtEpochMs: releaseEpoch,
  });
  expect(await page.evaluate(() => (window as SentinelWindow).__dispatchNoReloadToken)).toBe(
    sentinel
  );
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
  try {
    const bobPage = await bobCtx.newPage();
    const bobView = await openIssuePinnedToB(bobPage, target.key, "new", "bob");
    await waitForProcessBRelayListening(logs.processB);

    await expect(aliceView.control).toHaveAccessibleName("Referenced by (2)", { timeout: 15_000 });
    await expect(bobView.control).toHaveAccessibleName("Referenced by (2)", { timeout: 15_000 });
    // Pause B's next scan after LISTEN, break B's relay, revoke alice's access by making the
    // project private (owned by bob), then write a second citing comment on process A.
    const holdPromise = sendToProcess("b", "PUT", "/api/v1/_test/backlink-relay-pause", {
      held: true,
    });
    expect(await terminateProcessBRelay(logs.processB)).toBeGreaterThan(0);
    expect((await holdPromise).status).toBe(204);

    await sql(`update projects set visibility = 'private' where key = '${projectKey}'`);
    revoked = true;
    const aOffset = logOffset(logs.aPath);
    const bOffset = logOffset(logs.bPath);
    await createComment(
      host.key,
      { body: `Post-revocation citation to dispatch://${target.key}.` },
      { login: "bob", process: "a" }
    );
    await expect
      .poll(
        () =>
          parseStoredLine(readFileSync(logs.aPath, "utf8").slice(aOffset), target.key) !==
          undefined,
        { timeout: 15_000 }
      )
      .toBe(true);

    // Resume B's scan: bob draws 3, while B sends notice to 1 socket (bob alone) and alice gets none.
    expect(
      (await sendToProcess("b", "PUT", "/api/v1/_test/backlink-relay-pause", { held: false }))
        .status
    ).toBe(204);

    await expect(bobView.control).toHaveAccessibleName("Referenced by (3)", { timeout: 15_000 });

    const notice = parseNoticeLine(readFileSync(logs.bPath, "utf8").slice(bOffset), target.key);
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
  } finally {
    await bobCtx.close();
  }
});
