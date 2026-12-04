// Job: Give merge-reports.test.ts a row shared by both blobs and a failure only in sign-in.
import { expect, test } from "@playwright/test";

const signin = process.env.MERGE_FIXTURE_SIGNIN === "1";

test("shared row", () => {});
test(signin ? "sign-in row" : "first run row", () => {
  expect(signin).toBe(false);
});
