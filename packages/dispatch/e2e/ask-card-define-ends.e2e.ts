/** @stack real Define ends under model and database faults, with the page, model, trigger and
 *  stored rows recorded in each result's JSON timeline. The held insert cases are in
 *  ask-card-define-ends-held.e2e.ts. */
import { checkDefineEnds, DEFINE_ROW_TIMEOUT_MS, type DefineCase } from "./define-faults";
import { test } from "./test";

test.describe.configure({ retries: 0 });

const cases: readonly (readonly [DefineCase, string])[] = [
  ["a", "the model answers after 40 seconds"],
  ["b", "the model refuses every call with 429"],
  ["c", "the model refuses every call with 500"],
  ["d", "the insert is held for 45 seconds"],
  ["f", "the database refuses every insert"],
  ["i", "the database delays and then refuses every insert"],
];

for (const [letter, fault] of cases) {
  // SLOW(>=2s): the test seeds a real stack and drives the fault.
  test(`Define ends (${letter}): ${fault}`, async ({ browser }, testInfo) => {
    test.setTimeout(DEFINE_ROW_TIMEOUT_MS);
    await checkDefineEnds(browser, testInfo, letter);
  });
}
