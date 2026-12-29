import { defineConfig, devices } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: /(screenshots\.spec|walkthrough\.record)\.ts/,
  outputDir: "test-results",
  fullyParallel: false,
  workers: 1,
  reporter: "list",
  expect: { timeout: 30_000 },
  use: { ...devices["Desktop Chrome"], headless: true, trace: "retain-on-failure" },
});
