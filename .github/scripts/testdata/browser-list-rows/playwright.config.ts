// The Playwright configuration of the list-row check's fixtures
// (.github/scripts/testdata/browser-list-rows/README.md): one project named as a browser target's
// is, over one spec whose rows open no page, so no browser runs; retried once, as CI retries.
import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: /.*\.e2e\.ts/,
  retries: 1,
  workers: 1,
  projects: [{ name: "chromium" }],
});
