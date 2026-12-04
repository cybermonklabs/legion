// Job: Give the report inventory nested suites and distinguish two rows sharing a title.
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
