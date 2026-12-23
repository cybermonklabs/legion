import { expect, test } from "bun:test";

// What runner.sh exports as LEGION_BUN_BUDGET_END_MS under Bazel: LEGION_TEST_END, the end of the
// test's Bazel timeout in epoch seconds that bazel/sh/test-path.sh exports, less the runner's 5 s
// margin.
test("the runner exports the end of the Bazel test's budget", () => {
  expect(process.env.LEGION_TEST_END).toMatch(/^[0-9]+$/);
  expect(process.env.LEGION_BUN_BUDGET_END_MS).toBe(
    String(Number(process.env.LEGION_TEST_END) * 1000 - 5_000)
  );
});
