import { rmSync, writeFileSync } from "node:fs";
import { test as base } from "@playwright/test";

import { launchFirefoxInMemory } from "./browser-profiles";
import { stackValue } from "./harness-ports";
import { resetDatabase } from "./reset";
import { signIn } from "./users";

type DispatchOptions = {
  signedIn: string | false;
};

type DispatchFixtures = {
  freshDatabase: undefined;
};

export const test = base.extend<DispatchOptions & DispatchFixtures, { fileStore: boolean }>({
  signedIn: ["alice", { option: true }],
  fileStore: [false, { scope: "worker", option: true }],
  freshDatabase: [
    async ({ fileStore }, use) => {
      const guard = stackValue(process.env, "DISPATCH_E2E_FILE_STORE_GUARD");
      if (guard !== undefined) {
        if (fileStore && !process.env.DISPATCH_E2E_FILE_STORE_ENDPOINT) {
          throw new Error("Start the file store before starting Dispatch for this test.");
        }
        if (fileStore) writeFileSync(guard, "");
        else rmSync(guard, { force: true });
      }
      try {
        await resetDatabase();
        await use(undefined);
      } finally {
        if (guard !== undefined && fileStore) rmSync(guard, { force: true });
      }
    },
    { auto: true },
  ],
  context: async ({ context, signedIn, freshDatabase: _resetFirst }, use) => {
    if (signedIn !== false) {
      await signIn(context, signedIn);
    }
    await use(context);
  },
  playwright: [
    async ({ playwright }, use) => {
      const undo = launchFirefoxInMemory(playwright.firefox);
      try {
        await use(playwright);
      } finally {
        undo();
      }
    },
    { scope: "worker" },
  ],
});

export type {
  APIResponse,
  Browser,
  BrowserContext,
  CDPSession,
  Locator,
  Page,
  Request,
  Response,
  Route,
  TestInfo,
  WebSocket,
  WebSocketRoute,
} from "@playwright/test";
export { devices, expect } from "@playwright/test";
