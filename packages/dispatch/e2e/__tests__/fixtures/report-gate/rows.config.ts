// Job: List and run report gate fixture rows without opening a browser or starting a stack.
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
