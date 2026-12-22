/** @stack real the request count of a real page load in the test build: each row loads a seeded
 *  issue's Spec view in the build the browser targets serve (package.json's `build:web:test`) and
 *  counts what the load sent once `expectQueriesSettled` (e2e/traffic.ts) says it is done. */

/*
 * The control of `expectQueriesSettled`. The rows count exactly what `load-settled-expected.ts`
 * says, and the two late faults of `planted-faults/b6/` each add one read that the page starts
 * 300 ms after its reads have all answered, so nothing is in flight in those 300 ms (the query's
 * timer starts afresh whenever a read starts first; the notification is queued once, at idle):
 *
 * - `late-notification.patch` puts off by 300 ms the notify scheduler's run
 *   (`web/src/api/notify-scheduler.ts`) that tells a real notification, queued once the page's
 *   reads have all answered, after which its observer starts the read. The notification row's
 *   fact is the first answer's content, so only the scheduler's count of the notifications it
 *   holds and has not told (`scheduled`) can keep the helper waiting.
 * - `late-query.patch` starts a query that depends on the page's first answer on a 300 ms timer.
 *   The query row's fact is that query's own content, which only the helper's wait for its
 *   caller's fact can see.
 *
 * With either late patch the row passes only if the helper counts the late read, and with
 * `early-return.patch` beside it (the helper returns at once) the row fails. Two sharper helper
 * faults fail one row each: `ignore-scheduled.patch` (the notification row, with
 * `late-notification.patch`) and `skip-loaded.patch` (the query row, with `late-query.patch`).
 * `never-told.patch` holds the notification for good and `never-answered.patch` starts a read
 * that is never answered, so the helper fails the notification row with its own message at its
 * timeout; `missing-fact.patch` names a fact the page never draws, which fails the query row at
 * that fact before the helper reads any activity. Each row first requires the activity reading
 * itself, so neither can pass on the fallback of a build made without `DISPATCH_TEST_HOOKS=1`,
 * which `traffic.e2e.ts` tests on its own hand-written pages.
 *
 * The refreshes the app owes have their control in the row of `issue-page-threads.e2e.ts` that
 * opens two threads, whose second window would otherwise hold the reads the first read mark's
 * live event asked for: `ignore-owed.patch` makes the helper read no refresh as owed, and
 * `lost-owed.patch` makes the refresh scheduler (`web/src/api/query-refresh.ts`) drop a read the
 * one-a-second rule holds back from what it owes, while a timer of its own still starts it.
 *
 * `expectNothingLater`, which also runs the page's timers forward, has its control in the row of
 * `issue-dashboard-today.e2e.ts` that loads today's page and checks that it fetched no Dashboard
 * chunk: `idle-prefetch.patch` fetches that chunk 300 ms after the page's last fetch answered,
 * which the row must catch, and `no-timer-run.patch` makes the helper run no timer, with which
 * the row misses it. `unclocked-load.patch` watches that load with no page clock installed, which
 * the helper must refuse with its own message rather than pass on timers it cannot run. Three rows
 * that read what a load sent after the helper have a fault of their own, each a read a page timer
 * starts 1 s after the page's fetches have all answered, which the row must catch:
 * `late-thread-read.patch` reads a row's thread on the cold `/threads` load of
 * `issue-page-threads.e2e.ts`, `late-roster-read.patch` reads the full roster once `t k` of
 * `issue-page-v.e2e.ts` draws the Verification view, and `late-summary-read.patch` reads the
 * summary of each issue the rows of `issue-page-g.e2e.ts` cite.
 *
 * The rows load the Spec view, not the issue's bare address: that address opens the Dashboard,
 * whose chunk loads after the page's own, and whose render reads the issue's handoffs once that
 * chunk is in, with nothing in flight meanwhile. Measured on one worker, that read started 57 to
 * 134 ms after the helper returned in each of six loads; on four workers it started before, so
 * the count was 19 or 20 by the runner's load. Such a read is a caller's own to wait for, on what
 * it draws, and on the bare address would make the exact count below a race.
 */

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { createIssue, createProject } from "./api";
import { phase } from "./issue-page";
import { untilCountSettled } from "./live-socket-watch";
import { LOAD_SETTLED_EXPECTED } from "./load-settled-expected";
import { expect, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

const PROJECT = "SET";

async function seedIssue(): Promise<string> {
  await createProject({ key: PROJECT, name: "Settled loads" });
  const issue = await createIssue({ project: PROJECT, title: "A load to count" });
  return issue.key;
}

/** Once the seed's backlink count has settled, loads `key`'s page, waits for `loaded` and for the
 *  helper, and holds the count to `row`'s. */
async function expectLoadCounted(
  page: Page,
  key: string,
  row: keyof typeof LOAD_SETTLED_EXPECTED
): Promise<void> {
  const expected = LOAD_SETTLED_EXPECTED[row];
  // Until the seed's backlink count is stored, the page reads the issue again on its count's first
  // frame or on the notice of the count landing, and the load's count would hold those reads.
  await untilCountSettled(key);
  const traffic = watchApiRequests(page);
  await page.goto(presetPath(key, "spec"));
  expect(
    await page.evaluate(() => typeof window.__dispatchQueryActivity),
    "the page reads out no query activity, so the row would count on the quiet window of a build made without DISPATCH_TEST_HOOKS=1"
  ).toBe("function");
  await expectQueriesSettled(page, traffic, async () => {
    await expect(
      page.locator(expected.loaded),
      `${key}'s page drew no ${expected.loaded}`
    ).toBeVisible();
  });
  expect(traffic.byRoute(), `what ${key}'s page sent once its load was done`).toEqual(
    expected.requests
  );
}

test("a notification of the page's first answer is told before its load counts as done", async ({
  browser,
}) => {
  await phase(browser, seedIssue, (page, key) => expectLoadCounted(page, key, "notification"));
});

test("a query the page's first answer starts is answered before its load counts as done", async ({
  browser,
}) => {
  await phase(browser, seedIssue, (page, key) => expectLoadCounted(page, key, "query"));
});
