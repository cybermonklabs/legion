// Job: Let report-gate.test.ts list and run its timeout fixtures without a browser or stack.
import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: "**/timeouts-*.fixture.ts",
  outputDir: "test-results",
  workers: 1,
  retries: 1,
  projects: [{ name: "chromium", timeout: 60_000 }],
});
