import { defineConfig } from "@playwright/test";

// The deployed Machines test runs against a deployment's HTTPS origin with a person's saved
// sign-in. DISPATCH_MACHINES_LOCAL_HARNESS=1 is a test-only route: it accepts the loopback origin
// http://127.0.0.1:<port> of a local Dispatch (`bun run dispatch:local`) and nothing else, and
// without it an http origin is refused. Unset, DISPATCH_MACHINES_URL leaves `--list` working and fails
// each test (the spec's beforeEach).
const dispatchURL = process.env.DISPATCH_MACHINES_URL;
const storageState = process.env.DISPATCH_MACHINES_STORAGE_STATE;
const localHarness = process.env.DISPATCH_MACHINES_LOCAL_HARNESS;
if (localHarness !== undefined && localHarness !== "" && localHarness !== "1") {
  throw new Error("DISPATCH_MACHINES_LOCAL_HARNESS must be 1 or unset");
}

function originOf(value: string): string {
  const url = new URL(value);
  if (url.href !== `${url.origin}/`) {
    throw new Error("DISPATCH_MACHINES_URL must be an origin, with no path, query or fragment");
  }
  if (localHarness === "1") {
    if (url.protocol !== "http:" || url.hostname !== "127.0.0.1" || url.port === "") {
      throw new Error(
        "With DISPATCH_MACHINES_LOCAL_HARNESS=1, DISPATCH_MACHINES_URL must be http://127.0.0.1:<port> of a local Dispatch"
      );
    }
  } else if (url.protocol !== "https:") {
    throw new Error("DISPATCH_MACHINES_URL must be the HTTPS origin of the deployed Dispatch");
  }
  return url.origin;
}

const baseURL = dispatchURL ? originOf(dispatchURL) : undefined;

export default defineConfig({
  testDir: ".",
  testMatch: "machines-sessions.spec.ts",
  // A failed case saves the page's text, which can hold a person's session titles and messages.
  // e2e/test-results/ is ignored by git, so that text stays out of a push.
  outputDir: "../test-results",
  workers: 1,
  retries: 0,
  timeout: 360_000,
  use: {
    browserName: "chromium",
    ...(baseURL === undefined ? {} : { baseURL }),
    ...(storageState ? { storageState } : {}),
  },
});
