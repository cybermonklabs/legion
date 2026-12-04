import { expect, test } from "@playwright/test";

const mode = process.env.CONTRACT_FIXTURE_MODE;

test("[sr-fixture-a] fixture row", () => {
  expect(["pass", "skip", "expected-fail", "fail"]).toContain(mode);
});

// A describe title and a row title both form part of a Playwright row's identity.
test.describe("fixture group", () => {
  test("[sr-fixture-b] fixture row", () => {
    test.skip(mode === "skip", "Skip the second fixture row.");
    test.fail(mode === "expected-fail", "Expect the second fixture row to fail.");
    expect(mode).toBe("pass");
  });
});
