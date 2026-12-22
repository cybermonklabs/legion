import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: "witness.pw.ts",
  workers: 1,
  retries: 0,
  projects: [{ name: "chromium", use: { browserName: "chromium" } }],
  reporter: [["line"], ["json"], ["blob"]],
});
