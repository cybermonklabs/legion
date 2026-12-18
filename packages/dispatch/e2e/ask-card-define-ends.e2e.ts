/** @stack real Define ends under model and database faults, with the page, model, trigger and
 *  stored rows recorded in each result's JSON timeline (check df2038f1). */
import { checkDefineEnds, DEFINE_ROW_TIMEOUT_MS, type DefineCase } from "./define-faults";
import { test } from "./test";

test.describe.configure({ retries: 0 });

const cases: readonly (readonly [DefineCase, string])[] = [
  ["a", "the model answers after 40 seconds"],
  ["b", "the model refuses every call with 429"],
  ["c", "the model refuses every call with 500"],
  ["d", "the insert is held for 45 seconds"],
  ["e", "the insert sleeps for 200 seconds or until Dispatch ends it"],
  ["f", "the database refuses every insert"],
  ["h", "a second press after 35 seconds joins the held Define"],
  ["i", "the model answers after 20 seconds and the database refuses every insert"],
];

for (const [letter, fault] of cases) {
  // SLOW(>=2s): real 20/40/45/200-second faults and 30 seconds of sends watched after the answer.
  test(`Define ends (${letter}): ${fault}`, async ({ browser }, testInfo) => {
    test.setTimeout(DEFINE_ROW_TIMEOUT_MS);
    await checkDefineEnds(browser, testInfo, letter);
  });
}
