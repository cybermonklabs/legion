import { defineConfig, devices } from "@playwright/test";
import { heldFromHostNetwork } from "./chromium-network";
import shared from "./playwright.config";

export default defineConfig({
  ...shared,
  testMatch: /\/reasoning-kept\.manual\.ts$/,
  testIgnore: [],
  projects: heldFromHostNetwork([
    { name: "chromium", use: devices["Desktop Chrome"], retries: 0 },
    { name: "webkit", use: devices["Desktop Safari"], retries: 0 },
  ]),
});
