import { join } from "node:path";
import { defineConfig, devices } from "@playwright/test";

const directory = process.env.DISPATCH_CHECK_DIR;
const executablePath = process.env.DISPATCH_CHECK_CHROMIUM_EXECUTABLE;
const browserEnvironment: NodeJS.ProcessEnv = {};
for (const name of [
  "HOME",
  "PATH",
  "LANG",
  "LC_ALL",
  "TMPDIR",
  "LD_LIBRARY_PATH",
  "SSL_CERT_FILE",
  "SSL_CERT_DIR",
]) {
  const value = process.env[name];
  if (value !== undefined) browserEnvironment[name] = value;
}

export default defineConfig({
  testDir: ".",
  testMatch: "production-delete-check.spec.ts",
  ...(directory === undefined ? {} : { outputDir: join(directory, "playwright") }),
  reporter: [["list"]],
  workers: 1,
  retries: 0,
  timeout: 6 * 60_000,
  expect: { timeout: 15_000 },
  captureGitInfo: { commit: false, diff: false },
  use: {
    ...devices["Desktop Chrome"],
    browserName: "chromium",
    headless: true,
    actionTimeout: 15_000,
    navigationTimeout: 15_000,
    trace: "off",
    screenshot: "off",
    video: "off",
    launchOptions: {
      ...(executablePath === undefined ? {} : { executablePath }),
      env: browserEnvironment,
    },
  },
});
