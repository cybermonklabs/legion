// Job: Give report-gate.test.ts distinct rows to resolve under each job environment.
import { test } from "@playwright/test";

if (process.env.DISPATCH_E2E_PROCESSES === "2") {
  if (process.env.DISPATCH_E2E_SIGNIN === "oidc" && !process.env.DISPATCH_E2E_EMBEDDER) {
    test("sign-in on Dispatch A", () => {});
    test("completion on Dispatch B", () => {});
  } else if (process.env.DISPATCH_E2E_EMBEDDER === "1" && !process.env.DISPATCH_E2E_SIGNIN) {
    test("multiprocess with embedder", () => {});
  }
} else if (process.env.DISPATCH_E2E_EMBEDDER === "fake") {
  test("fake embedder", () => {});
} else {
  test("stock environment", () => {});
  test("non-default project", () => {});
}
