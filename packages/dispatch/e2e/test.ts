import { test as base } from "@playwright/test";

import { launchFirefoxInMemory } from "./browser-profiles";
import type { ConversationChoice } from "./conversation-option";
import { resetDatabase } from "./reset";
import { signIn } from "./users";

type DispatchOptions = {
  signedIn: string | false;
  conversation: ConversationChoice;
};

type DispatchFixtures = {
  freshDatabase: undefined;
};

export const test = base.extend<DispatchOptions & DispatchFixtures>({
  signedIn: ["alice", { option: true }],
  conversation: ["today", { option: true }],
  freshDatabase: [
    // biome-ignore lint/correctness/noEmptyPattern: the reset takes no other fixture.
    async ({}, use) => {
      await resetDatabase();
      await use(undefined);
    },
    { auto: true },
  ],
  context: async ({ context, conversation, signedIn, freshDatabase: _resetFirst }, use) => {
    if (signedIn !== false) {
      await signIn(context, signedIn, { conversation });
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
