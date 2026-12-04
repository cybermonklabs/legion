// Job: Give both blobs a shared row and put the failure in the sign-in blob alone.
import { expect, test } from "@playwright/test";

const signin = process.env.MERGE_FIXTURE_SIGNIN === "1";

test("shared row", () => {});
test(signin ? "sign-in row" : "first run row", () => {
  expect(signin).toBe(false);
});
