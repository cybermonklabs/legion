/** @stack real Define ends while PostgreSQL holds its insert. The Bazel shard sets a
 *  10-second server bound, and the browser's clock still reaches the second press at 35 seconds. */
import { checkDefineEnds, DEFINE_ROW_TIMEOUT_MS, type DefineCase } from "./define-faults";
import { test } from "./test";

test.describe.configure({ retries: 0 });

const cases: readonly (readonly [DefineCase, string])[] = [
  ["e", "the insert sleeps for 200 seconds or until Dispatch ends it"],
  ["h", "a second press after 35 seconds joins the held Define"],
];

for (const [letter, fault] of cases) {
  // SLOW(>=2s): the test seeds a real stack and waits for Dispatch to end the held insert.
  test(`Define ends (${letter}): ${fault}`, async ({ browser }, testInfo) => {
    test.setTimeout(DEFINE_ROW_TIMEOUT_MS);
    await checkDefineEnds(browser, testInfo, letter);
  });
}
