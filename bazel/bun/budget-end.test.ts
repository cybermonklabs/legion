import { expect, test } from "bun:test";

// What runner.sh exports as LEGION_BUN_BUDGET_END_MS, the end of the Bazel test's budget in epoch
// milliseconds: LEGION_TEST_END, the end of the test's Bazel timeout in epoch seconds that
// bazel/sh/test-path.sh exports, less the runner's 5 s margin; the runner's own start, which comes
// before this process's, plus TEST_TIMEOUT less the margin, where BUDGET_END_FROM=runner says the
// target gave the runner no whole seconds there; and the end already set (BUDGET_END_WANT names it)
// where that is earlier.
const MARGIN_MS = 5_000;

test("the runner exports the end of the Bazel test's budget", () => {
  const exported = process.env.LEGION_BUN_BUDGET_END_MS;
  expect(exported).toMatch(/^[0-9]+$/);
  const end = Number(exported);
  const budget = Number(process.env.TEST_TIMEOUT) * 1000 - MARGIN_MS;
  const want = process.env.BUDGET_END_WANT;
  if (want !== undefined) {
    expect(end).toBe(Number(want));
  } else if (process.env.BUDGET_END_FROM === "runner") {
    // The runner started before this process, and its copy of the declared files took seconds.
    expect(end).toBeLessThanOrEqual(performance.timeOrigin + budget);
    expect(end).toBeGreaterThan(performance.timeOrigin - 30_000 + budget);
  } else {
    expect(process.env.LEGION_TEST_END).toMatch(/^[0-9]+$/);
    expect(end).toBe(Number(process.env.LEGION_TEST_END) * 1000 - MARGIN_MS);
  }
});
