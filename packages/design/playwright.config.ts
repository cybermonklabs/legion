import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { defineConfig, devices } from "@playwright/test";

process.env["DESIGN_CONSUMER_OUT"] ??= mkdtempSync(join(tmpdir(), "design-consumer-"));
const out = process.env["DESIGN_CONSUMER_OUT"];
const built = process.env["DESIGN_CONSUMER_BUILT"];
const preview = "bun x vite preview --host 127.0.0.1 --port 0";

export default defineConfig({
  testDir: "consumer",
  testMatch: "*.e2e.ts",
  fullyParallel: true,
  forbidOnly: true,
  outputDir: `${out}-results`,
  reporter: "list",
  projects: [
    { name: "chromium", use: { ...devices["Desktop Chrome"] } },
    { name: "webkit", use: { ...devices["Desktop Safari"] } },
  ],
  webServer: {
    command:
      built === undefined
        ? `bun x vite build --config consumer/vite.config.ts --emptyOutDir --outDir ${out} && ${preview} --config consumer/vite.config.ts --outDir ${out}`
        : `${preview} --outDir ${built}`,
    wait: {
      stdout: /\bLocal: +(?<PLAYWRIGHT_TEST_BASE_URL>http:\/\/127\.0\.0\.1:[1-9]\d*\/)/,
    },
    timeout: 60_000,
  },
});
