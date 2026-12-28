import { tmpdir } from "node:os";
import { join } from "node:path";
import { defineConfig } from "@playwright/test";
import { browserOriginPrefix } from "./e2e/scenario";
import { callerHeader } from "./server/http";

export default defineConfig({
  testDir: "e2e",
  testMatch: "*.e2e.ts",
  forbidOnly: true,
  fullyParallel: true,
  reporter: "list",
  outputDir: join(tmpdir(), "activity-browser-results", String(process.pid)),
  workers: 2,
  use: {
    browserName: "chromium",
    extraHTTPHeaders: { [callerHeader]: "reader@example.invalid" },
  },
  projects: [
    {
      name: "desktop",
      use: { viewport: { width: 1280, height: 800 } },
      testMatch: "pending-inert.e2e.ts",
    },
    {
      name: "phone",
      use: { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true },
    },
  ],
  webServer: {
    command: 'bun e2e/serve.ts "$ACTIVITY_E2E_PREVIEW"',
    env: { ACTIVITY_E2E_PREVIEW: process.env.ACTIVITY_E2E_PREVIEW ?? "preview" },
    wait: {
      stdout: new RegExp(
        String.raw`^${RegExp.escape(browserOriginPrefix)}(?<playwright_test_base_url>http://127\.0\.0\.1:\d+)$`,
        "m"
      ),
    },
    gracefulShutdown: { signal: "SIGTERM", timeout: 5_000 },
    reuseExistingServer: false,
  },
});
