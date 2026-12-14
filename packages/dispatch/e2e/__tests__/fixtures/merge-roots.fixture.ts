// Job: Give merge-reports.test.ts a row shared by both blobs and a failure only in sign-in.
import { expect, test } from "@playwright/test";

const signin = process.env.MERGE_FIXTURE_SIGNIN === "1";

// SLOW(>=2s): a loaded runner's time for this empty row is no finding of the report gate's tests.
test("shared row", () => {});
// SLOW(>=2s): a loaded runner's time for this empty row is no finding of the report gate's tests.
test(signin ? "sign-in row" : "first run row", () => {
  expect(signin).toBe(false);
});
