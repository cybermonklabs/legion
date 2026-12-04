// Job: Run the gate's timeout fixtures without starting a browser or a stack.
import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: "**/timeouts-*.fixture.ts",
  outputDir: "test-results",
  workers: 1,
  retries: 1,
  projects: [{ name: "chromium", timeout: 60_000 }],
});
