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
import { largeIssueArms, NOTHING, recordMoves } from "./backlink-count-awaited-helpers";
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
  type RequestWindowRecord,
  type WindowApiRequest,
  windowRequestLine,
} from "./event-feed-flush";
import { withIssuePage } from "./issue-page-option";
import { watchLiveSockets } from "./live-socket-watch";
import { sql } from "./psql";
import { expectLoadSettled, watchInFlight } from "./traffic";

/** How long the page must have had nothing in flight, with its API requests held, before a turn's
 *  reset leaves it. */
const RESET_QUIET_MS = 100;

const AWAITED_SAVE_RUNS = 10;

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
        // Count the live socket's notices inside each timed window: today's page may read
        // its issue once more for each notice.
        const liveSockets = watchLiveSockets(page);
        // What the page has in flight, from before it loads anything, so an act's `after` can wait
        // for the page to go quiet (`removeUpload`).
        const traffic = { quietFor: watchInFlight(page) };
        const width = await assertProjectViewport(page, testInfo);
        const act = AWAITED_ACTS[row.id];
        if (act === undefined) throw new Error(`no act drives the awaited-save row "${row.id}"`);
        const isolateTurns = row.id === "answer-decline-clarify-ask";
        // The server log's offset after the reset of this side's turn before, from which its next
        // turn reads that the turn before left no failed request in the log.
        let resetAt: number | undefined;
        if (pageKind === "new") await withIssuePage(page.context(), "alice");
        // Today's request window ends no earlier than the event feed's 100 ms batch flush after
        // the act. Observe that flush on every document load of today's page, identically on both
        // `main`'s and the head's untouched web bundles.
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
          // page, the request window stays open past the drawn result until the
          // later of two points: the event feed's 100 ms batch carrying the act's last event has
          // flushed and every `/api/` read it started has answered, and 2,000 ms after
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
          // Diagnostic only: the page's notes of how it routed each ask read (`refreads-diag.ts`),
          // since the previous run's window, each timed from the click.
          let refreadsDiag: unknown = null;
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
              refreadsDiag = await page.evaluate((click) => {
                const diag: unknown = Reflect.get(window, "__cpfRefReadsDiag");
                if (
                  typeof diag !== "object" ||
                  diag === null ||
                  !("drain" in diag) ||
                  typeof diag.drain !== "function"
                ) {
                  return null;
                }
                const drained: unknown = diag.drain();
                if (!Array.isArray(drained)) return null;
                return drained.map((entry) =>
                  typeof entry === "object" && entry !== null && "t" in entry && typeof entry.t === "number"
                    ? { ...entry, t: Math.round((entry.t - click) * 100) / 100 }
                    : entry
                );
              }, clickPageNow);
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
          const pageIssue = /^\/issues\/([^/]+)/.exec(new URL(page.url()).pathname)?.[1] ?? null;
          if (isolateTurns) {
            resetAt = await resetTurn({
              from: turnFrom,
              page,
              settled: () =>
                expectLoadSettled(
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
              page_issue: pageIssue,
              playwright_ms: hundredths(playwrightMs),
              preparation_quiet: preparationQuiet,
              quiet_before_ms: hundredths(quietBeforeMs),
              refreads_diag: refreadsDiag,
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
          // today's page with main's requests and click-to-draw time. The latency limits apply
          // only to timed runs on the new page.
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
