import { defineConfig } from "@playwright/test";

const dispatchURL = process.env.DISPATCH_URL;
const storageState = process.env.DISPATCH_BROWSER_STORAGE_STATE;
if (!dispatchURL || !storageState) {
  throw new Error("Set DISPATCH_URL and DISPATCH_BROWSER_STORAGE_STATE from a person's Dispatch sign-in");
}
const baseURL = new URL(dispatchURL);
if (baseURL.protocol !== "https:" || baseURL.href !== `${baseURL.origin}/`) {
  throw new Error("DISPATCH_URL must be the HTTPS origin of the deployed Dispatch");
}

export default defineConfig({
  testDir: ".",
  testMatch: "machines-sessions.spec.ts",
  workers: 1,
  retries: 0,
  timeout: 240_000,
  use: { baseURL: baseURL.origin, storageState, browserName: "chromium" },
});
