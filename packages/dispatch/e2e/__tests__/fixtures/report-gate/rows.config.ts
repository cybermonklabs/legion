// Job: Let report-gate.test.ts list and run its fixture rows without a browser or stack.
import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: /\.(fixture|e2e)\.ts$/,
  outputDir: "test-results",
  workers: 1,
  projects: [
    { name: "chromium", grepInvert: /non-default project/ },
    { name: "iphone", default: false },
  ],
});
