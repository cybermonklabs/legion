/** @stack real Define ends while the database holds its insert until Dispatch's own bound on one
 *  Define ends it (check df2038f1, cases e and h). Its full-lane shard gives Dispatch a 10-second
 *  bound (DISPATCH_TEST_DEFINE_BOUND in browser-groups.bzl), shorter than the page's own; the rows
 *  read that bound and check that Dispatch ended the statement within it. */
import { checkDefineEnds, DEFINE_ROW_TIMEOUT_MS, type DefineCase } from "./define-faults";
import { test } from "./test";

test.describe.configure({ retries: 0 });

const cases: readonly (readonly [DefineCase, string])[] = [
  ["e", "the insert sleeps for 200 seconds or until Dispatch ends it"],
  ["h", "a second press after 35 seconds joins the held Define"],
];

for (const [letter, fault] of cases) {
  // SLOW(>=2s): a real stack's seed and trigger, and the insert held until Dispatch's bound ends it.
  test(`Define ends (${letter}): ${fault}`, async ({ browser }, testInfo) => {
    test.setTimeout(DEFINE_ROW_TIMEOUT_MS);
    await checkDefineEnds(browser, testInfo, letter);
  });
}
