/** @stack real A committed Define whose server is killed before answering is recovered by the
 *  other process on the same database, with no second model call (check df2038f1, case g). */
import { checkDefineEnds, DEFINE_ROW_TIMEOUT_MS } from "./define-faults";
import { test } from "./test";

test.describe.configure({ retries: 0 });

test("Define ends (g): another process returns the committed definition after SIGKILL", async ({
  browser,
}, testInfo) => {
  test.setTimeout(DEFINE_ROW_TIMEOUT_MS);
  await checkDefineEnds(browser, testInfo, "g");
});
