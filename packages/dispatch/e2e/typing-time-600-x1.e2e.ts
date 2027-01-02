/** @stack real scratch timing of keys typed in the conversation tree, not for merge */

import { expect, test } from "./test";
import { timeTyping } from "./typing-time";

test.use({
  deviceScaleFactor: 2,
  hasTouch: true,
  isMobile: true,
  viewport: { height: 664, width: 390 },
});

// SLOW(>=2s): scratch timing, runs of 19 keys in turn for each variant.
test("typing-time-600-x1: keys typed in the blank line, each variant in turn", async ({ page }) => {
  test.setTimeout(870_000);
  const table = await timeTyping(page, {
    rows: 600,
    runs: 10,
    slow: 1,
    ways: [
      { notice: false, variants: ["main", "both"] },
      { notice: true, variants: ["main", "cause 1", "cause 2", "both"] },
    ],
  });
  expect(table).toBe("");
});
