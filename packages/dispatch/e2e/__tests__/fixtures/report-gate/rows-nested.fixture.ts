// Job: Give report-gate.test.ts nested suites and rows that share a title but not a key.
import { test } from "@playwright/test";

// SLOW(>=2s): The first describe tests inherited markers.
test.describe("outer", () => {
  test.describe("inner", () => {
    test("shared title", () => {});
  });
});

test.describe("another describe", () => {
  test("shared title", () => {});
});

test.skip("skipped", () => {});
