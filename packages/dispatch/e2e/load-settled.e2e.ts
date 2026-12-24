/** @stack real the request count of a real page load in the test build: each row loads a seeded
 *  issue's Spec view in the build the browser targets serve (package.json's `build:web:test`) and
 *  counts what the load sent once `expectQueriesSettled` (e2e/traffic.ts) says it is done. */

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
