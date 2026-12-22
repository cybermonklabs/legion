import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { TEST_LONG_GUARD_MS, TEST_MAIN_GUARD_MS } from "./command-guards";

// The rows that take a command's guard in a bare `bun test` read it from test/command-guards.ts; a
// script whose --timeout changed alone would leave those rows a guard below their command's.
test("test/command-guards.ts holds the guards test:main and test:long pass", () => {
  const { scripts } = JSON.parse(
    readFileSync(join(import.meta.dir, "..", "package.json"), "utf8")
  ) as {
    scripts: Record<string, string>;
  };
  expect(scripts["test:main"]).toContain(`--timeout ${TEST_MAIN_GUARD_MS} `);
  expect(scripts["test:long"]).toContain(`--timeout ${TEST_LONG_GUARD_MS} `);
});
