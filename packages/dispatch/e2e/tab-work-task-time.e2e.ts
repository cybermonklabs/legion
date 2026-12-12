/** @stack real its claim is a wall-clock reading of Chromium's own task-time metric, so it runs one
 *  row at a time in chromium-alone; its pages are blank and read nothing of the server */
import { performance } from "node:perf_hooks";
import { setTimeout as sleep } from "node:timers/promises";

import { openTaskTime, readTaskTime, type TaskTimeSession } from "./tab-work/task-time";
import { expect, type Page, test } from "./test";

/**
 * The tab-work measure's task-time reader (`e2e/tab-work/task-time.ts`) against a page's own
 * work. The measure names a settle busy only where a stalled tab's `TaskDuration` grew by at least
 * half of the wall time it waited, so the reader must see a main thread held as held and an idle
 * one as idle: a page that holds its main thread about 5 s with fixed work reads a change of at
 * least 4 s, and an idle page over the same wall time reads a change below 1 s. No page clock is
 * installed. The claim is a wall-clock time, so the file runs in `chromium-alone` alone
 * (`clockSpecNames` in `e2e/configurations.ts`), the one engine with the DevTools metric, on one
 * worker: `bun run e2e -- --project=chromium-alone e2e/tab-work-task-time.e2e.ts --workers=1`.
 */

/** How long the busy page holds its main thread, and the bounds each page's change is held to. */
const BUSY_MS = 5_000;
const BUSY_AT_LEAST_MS = 4_000;
const IDLE_BELOW_MS = 1_000;
/** How long one TaskDuration read may go unanswered: a page that runs no task answers at once. */
const READ_MS = 10_000;
/** The rounds of fixed work the page is timed over to learn how many rounds make `BUSY_MS` on
 *  this machine: a few hundred milliseconds of work. */
const CALIBRATION_ROUNDS = 200;

test.use({ signedIn: false });

/** Holds `page`'s main thread for `rounds` rounds of fixed work in one task: a million steps a
 *  round of a multiply-add chain, each step on the last one's value, which the page answers, so
 *  no compiler can drop or shorten the work. It reads no clock. */
function work(page: Page, rounds: number): Promise<number> {
  return page.evaluate((count) => {
    let value = 1;
    for (let round = 0; round < count; round += 1) {
      for (let step = 0; step < 1_000_000; step += 1) {
        value = (Math.imul(value, 1_103_515_245) + 12_345) | 0;
      }
    }
    return value;
  }, rounds);
}

/** How many rounds of `work` hold `page`'s main thread about `ms` here: one timed run of
 *  `CALIBRATION_ROUNDS`, after one untimed run that compiles the loop. */
async function roundsFor(page: Page, ms: number): Promise<number> {
  await work(page, CALIBRATION_ROUNDS);
  const from = performance.now();
  await work(page, CALIBRATION_ROUNDS);
  return Math.ceil((CALIBRATION_ROUNDS * ms) / (performance.now() - from));
}

/** The page's cumulative TaskDuration now, with the Node wall time of its answer; a read that
 *  gives no number fails the row with what it gave. */
async function taskTime(session: TaskTimeSession) {
  const read = await readTaskTime(session, READ_MS);
  if (read.state !== "read") {
    throw new Error(`the TaskDuration read gave no number: ${JSON.stringify(read)}`);
  }
  return read;
}

// SLOW(>=2s): it holds one page's main thread about 5 s, then reads an idle page as long.
test("a page that holds its main thread about 5 s reads a TaskDuration change of at least 4 s, and an idle page over the same wall time reads one below 1 s", async ({
  context,
}) => {
  const busy = await context.newPage();
  const busySession = await openTaskTime(busy);
  const rounds = await roundsFor(busy, BUSY_MS);
  const busyStart = await taskTime(busySession);
  await work(busy, rounds);
  const busyEnd = await taskTime(busySession);
  const wallMs = busyEnd.answeredAtMs - busyStart.answeredAtMs;

  const idle = await context.newPage();
  const idleSession = await openTaskTime(idle);
  const idleStart = await taskTime(idleSession);
  // The idle page's span is the reading itself: it stays idle as long as the busy page's two
  // reads were apart, a millisecond more since a timer can fire a millisecond early.
  await sleep(Math.ceil(wallMs) + 1);
  const idleEnd = await taskTime(idleSession);

  expect(
    busyEnd.ms - busyStart.ms,
    `the busy page's TaskDuration change over ${wallMs} ms`
  ).toBeGreaterThanOrEqual(BUSY_AT_LEAST_MS);
  expect(idleEnd.answeredAtMs - idleStart.answeredAtMs).toBeGreaterThanOrEqual(wallMs);
  expect(
    idleEnd.ms - idleStart.ms,
    `the idle page's TaskDuration change over ${wallMs} ms`
  ).toBeLessThan(IDLE_BELOW_MS);
});
