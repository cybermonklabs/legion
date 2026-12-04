// Job: Make real Playwright blobs from different roots without starting a browser.
import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  // Beside this copy of the config, in the test's scratch directory: Playwright's default is the
  // package's own test-results/, which a test run must not write.
  outputDir: "test-results",
  testMatch: "merge-roots.fixture.ts",
  reporter: "list",
  tag: process.env.DISPATCH_E2E_REPORT_TAG,
  workers: 1,
});
