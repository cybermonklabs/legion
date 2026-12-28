import { defineConfig } from "@playwright/test";
import { heldFromHostNetwork } from "./chromium-network";
const out = process.env.TEST_UNDECLARED_OUTPUTS_DIR!;
export default defineConfig({
  testDir: "./__tests__/fixtures/first-page",
  testMatch: "**/witness.pw.ts",
  globalSetup: "./boundary-setup.ts",
  outputDir: `${out}/results`,
  reporter: [["blob", { outputDir: `${out}/blob-report` }], ["json", { outputFile: `${out}/playwright-report.json` }], ["list"]],
  projects: heldFromHostNetwork([{ name: "chromium" }]),
  workers: 1,
});
