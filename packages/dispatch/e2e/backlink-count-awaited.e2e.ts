/**
 * Browser checks for `c-page` awaited saves (plan section 11): `AwaitedSave/<page>/<act>` for
 * every row of `e2e/awaited-saves.ts` over the production-sized corpus (`SHAPEA`..`SHAPEJ`, each
 * with large issue `SHAPEx-1`).
 *
 * Every row is tagged `@corpus @phone` so both `chromium` (1440 px) and `iphone` (390 px) run it,
 * skips unless `DISPATCH_E2E_CORPUS=1`, imports `test` from `./corpus-test` (no database reset),
 * and asserts its viewport width first.
 *
 * @stack real the issue read's stored count and its count source, the live socket's backlink_count
 * frames and the server's timing over the production-sized corpus, which no recording holds
 */

import type { Request } from "@playwright/test";

import { AWAITED_SAVE_ROWS, awaitedSaveCases } from "./awaited-saves";
import { soloRuns, TURNS_TEST_TIMEOUT_MS, turnsFromEnvironment } from "./awaited-turns";
import { AWAITED_ACTS } from "./backlink-count-awaited-acts";
import {
  expectReadLimits,
  type PageClockTimes,
  requireClockValues,
} from "./backlink-count-awaited-clock";
import {
  expectQuietFor,
  largeIssueArms,
  NOTHING,
  recordMoves,
} from "./backlink-count-awaited-helpers";
import { failedRequestsSince, resetTurn } from "./backlink-count-awaited-reset";
import {
  type AccessLine,
  AWAITED_MARK_STATS,
  AWAITED_ON_MAIN,
  assertProjectViewport,
  awaitAccessLines,
  countWorkQuiet,
  flushedMarkStats,
  hundredths,
  type MarksSpent,
  marksSpent,
  PRIMARY_ISSUE,
  quietMarkStats,
  serverLogOffset,
} from "./backlink-count-pages-helpers";
import { expect, test } from "./corpus-test";
import { type DrawnStamps, watchDrawn } from "./drawn-watch";
import {
  awaitEventFeedFlush,
  awaitPreparationQuiet,
  installEventFeedFlushWatcher,
  type PreparationQuiet,
  preparationQuietFromClick,
  type RequestWindowRecord,
  type WindowApiRequest,
  windowRequestLine,
} from "./event-feed-flush";
import { installFocusLog } from "./focus-log";
import { withIssuePage } from "./issue-page-option";
import { watchLiveSockets } from "./live-socket-watch";
import { sql } from "./psql";
import { watchApiRequests } from "./traffic";

const RESET_QUIET_MS = 100;

const AWAITED_SAVE_RUNS = 10;

test.describe("awaited saves", () => {
  test.use({ corpusCountState: AWAITED_ON_MAIN ? "any" : "stored" });

  for (const { page: pageKind, row } of awaitedSaveCases(AWAITED_SAVE_ROWS)) {
    test(`AwaitedSave/${pageKind}/${row.act} @corpus @phone`, async ({
      corpus,
      page,
    }, testInfo) => {
      const turns = turnsFromEnvironment();
      test.setTimeout(turns === undefined ? 600_000 : TURNS_TEST_TIMEOUT_MS);
      let restore: (() => Promise<void>) | undefined;
      try {
        const liveSockets = watchLiveSockets(page);
        const traffic = watchApiRequests(page);
        await installFocusLog(page);
        const width = await assertProjectViewport(page, testInfo);
        const act = AWAITED_ACTS[row.id];
        if (act === undefined) throw new Error(`no act drives the awaited-save row "${row.id}"`);
        const isolateTurns = row.id === "answer-decline-clarify-ask";
        let resetAt: number | undefined;
        if (pageKind === "new") await withIssuePage(page.context(), "alice");
        if (pageKind === "today") await installEventFeedFlushWatcher(page);

        const beforeRuns = await largeIssueArms();
        restore = await act.beforeRuns?.();
        await recordMoves(corpus, `${row.act}'s preparation`, beforeRuns, NOTHING);
        if (!AWAITED_ON_MAIN) await countWorkQuiet(`${row.act}'s preparation`);
        await turns?.ready();
        const runs = turns?.runs ?? soloRuns(AWAITED_SAVE_RUNS);
        for (const scheduled of runs) {
          const { run } = scheduled;
          const name = `AwaitedSave/${pageKind}/${row.act} run ${run} (${width}px)`;
          await turns?.take(scheduled);
          if (resetAt !== undefined) {
            const failed = failedRequestsSince(resetAt);
            if (failed.length > 0) {
              throw new Error(
                `${name}: the turn before left failed requests in the server's log after its reset: ${failed.map((line) => `${line.method} ${line.path} ${line.status}`).join(", ")}`
              );
            }
          }
          if (run > 1) {
            await corpus.verify();
          }
          const tag = `${row.id}-${pageKind}-${width}-run-${String(run).padStart(2, "0")}`;
          const atStart = await largeIssueArms();
          const turnFrom = isolateTurns ? serverLogOffset() : 0;
          const socketsFrom = liveSockets.opened.length;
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
          const quietBeforeMs = AWAITED_ON_MAIN
            ? null
            : await countWorkQuiet(`${name} before the click`);
          const marksBefore =
            AWAITED_MARK_STATS && scheduled.set !== "warm"
              ? await quietMarkStats(`${name} before the click`)
              : null;
          let preparationQuiet: PreparationQuiet | undefined;
          if (pageKind === "today") {
            // Both servers' pages reach the act's last steps, and its click, with the
            // conversation's read mark settled and the refresh scheduler in the same state: a
            // second past the preparation's last fetch, so the flush defers no read on one side
            // that it sends at once on the other, and neither side writes its read mark inside
            // the act's request window.
            preparationQuiet = await awaitPreparationQuiet(page);
          }
          await prepared.ready?.();
          await prepared.pageClock?.install();
          const hold = /^(margin|conversation):(\d+)$/.exec(process.env["DISPATCH_E2E_HOLD"] ?? "");
          const heldList = (url: URL) =>
            /^\/api\/v1\/issues\/[^/]+\/comments$/.test(url.pathname) &&
            url.searchParams.has("artifact") === (hold?.[1] === "margin");
          let holdsLeft = 1;
          if (hold !== null) {
            await page.route(heldList, async (route) => {
              if (holdsLeft === 0) return route.continue();
              holdsLeft -= 1;
              const response = await route.fetch();
              await new Promise((resolve) => setTimeout(resolve, Number(hold[2])));
              await route.fulfill({ response });
            });
          }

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
          const watch = await watchDrawn(page, name, prepared.drawnWhen);
          const clickPageNow = pageKind === "today" ? watch.installedAt : 0;
          const started = performance.now();
          try {
            await prepared.save();
            stamps = await watch.read();
            await prepared.drawn();
            playwrightMs = performance.now() - started;
            await watch.agree();
            if (pageKind !== "today") {
              noticesTo = liveSockets.received.length;
              detachRequestWatchers();
            }
            clock = await prepared.pageClock?.read();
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
            const actLastEventId =
              pageKind === "today"
                ? BigInt((await sql("select coalesce(max(id), 0) from events")).trim())
                : 0n;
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
            marks = marksBefore === null ? null : marksSpent(marksBefore, await flushedMarkStats());
          } finally {
            detachRequestWatchers();
          }
          if (hold !== null) await page.unroute(heldList);
          const listEnds = sent
            .filter(({ request }) => new URL(request.url()).pathname.endsWith("/comments"))
            .slice(0, 2)
            .map(({ request }) => {
              const { responseEnd, startTime } = request.timing();
              const kind = new URL(request.url()).searchParams.has("artifact") ? "margin" : "conversation";
              return { end: startTime + responseEnd, kind, start: startTime };
            });
          const elapsedMs = stamps.drawn_at - stamps.input_at;
          const windowEndMs = requestWindow?.window_end_ms;
          const requests = sent
            .filter(({ at }) => windowEndMs === undefined || at - started <= windowEndMs)
            .map((entry) => {
              const took = entry.request.timing().responseEnd;
              return `${windowRequestLine(entry, started)} ${took < 0 ? "unanswered" : `${Math.round(took)}ms`}`;
            });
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
          if (!AWAITED_ON_MAIN) await countWorkQuiet(`${name} after the run`);
          const pageIssue = /^\/issues\/([^/]+)/.exec(new URL(page.url()).pathname)?.[1] ?? null;
          if (isolateTurns) {
            resetAt = await resetTurn({
              from: turnFrom,
              page,
              settled: () =>
                expectQuietFor(
                  traffic,
                  RESET_QUIET_MS,
                  `${name}: the page never went quiet before its turn's reset`
                ),
              sockets: liveSockets.opened.length - socketsFrom,
            });
          }
          turns?.pass(scheduled);

          console.log(
            JSON.stringify({
              act: row.act,
              after_q: afterQ,
              before_q: beforeQ,
              check: "c-page:awaited-save",
              elapsed_ms: hundredths(elapsedMs),
              held: holdsLeft === 0 ? process.env["DISPATCH_E2E_HOLD"] : null,
              issue: target,
              list_ends: listEnds,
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
              page_issue: pageIssue,
              playwright_ms: hundredths(playwrightMs),
              preparation_quiet:
                preparationQuiet === undefined
                  ? undefined
                  : preparationQuietFromClick(preparationQuiet, clickPageNow),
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
          if (AWAITED_ON_MAIN || scheduled.set === "warm" || pageKind === "today") {
            continue;
          }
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
