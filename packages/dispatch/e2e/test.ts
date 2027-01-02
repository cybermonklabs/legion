import { readFileSync, rmSync } from "node:fs";
import { test as base } from "@playwright/test";

import * as api from "./api";
import { launchFirefoxInMemory } from "./browser-profiles";
import type { ConversationChoice } from "./conversation-option";
import { type BlockSeed, resetDatabase, type SeededIds, stackBlockStates } from "./reset";
import { markTestCalls } from "./test-call";
import { signIn } from "./users";

export type { BlockSeed, SeededIds } from "./reset";

let blockStateCalls = 0;

export const NO_SERVER_STATE = {
  description: "the row writes its page itself",
  type: "no-server-state",
};

type DispatchOptions = {
  signedIn: string | false;
  conversation: ConversationChoice;
  seededByBlock: boolean;
};

type DispatchFixtures = {
  freshDatabase: undefined;
};

type DispatchWorkerFixtures = {
  blockState: <Ids extends SeededIds>(seed: BlockSeed<Ids>) => Promise<Ids>;
};

export const test = base.extend<DispatchOptions & DispatchFixtures, DispatchWorkerFixtures>({
  signedIn: ["alice", { option: true }],
  conversation: ["today", { option: true }],
  seededByBlock: [false, { option: true }],
  blockState: [
    // biome-ignore lint/correctness/noEmptyPattern: the worker's states take no other fixture.
    async ({}, use) => {
      const states = stackBlockStates(api, (title, body) => base.step(title, body));
      try {
        await use((seed) => {
          blockStateCalls += 1;
          return states.state(seed);
        });
      } finally {
        await states.dispose();
      }
    },
    { scope: "worker" },
  ],
  freshDatabase: [
    async ({ seededByBlock }, use, testInfo) => {
      if (testInfo.annotations.some(({ type }) => type === NO_SERVER_STATE.type)) {
        await use(undefined);
        return;
      }
      const before = blockStateCalls;
      if (!seededByBlock) await resetDatabase();
      await use(undefined);
      const notes = `${process.env.TEST_TMPDIR ?? "/work/tmp"}/rehearsal-410.log`;
      try {
        for (const line of readFileSync(notes, "utf8").split("\n")) {
          if (line !== "") console.log(`${line} test=${testInfo.file.split("/e2e/").at(-1)}:${testInfo.line}`);
        }
        rmSync(notes);
      } catch {}
      if (testInfo.status !== testInfo.expectedStatus) return;
      if (seededByBlock && blockStateCalls === before) {
        throw new Error(
          "This row declares test.use({ seededByBlock: true }) but never calls blockState."
        );
      }
      if (!seededByBlock && blockStateCalls !== before) {
        throw new Error(
          "This row calls blockState. Set test.use({ seededByBlock: true }) in its describe block."
        );
      }
    },
    { auto: true },
  ],
  context: async ({ context, conversation, signedIn, freshDatabase: _resetFirst }, use) => {
    markTestCalls(context.request);
    context.on("response", (response) => {
      if (response.status() !== 410 || !response.url().includes("/api/")) return;
      const at = base.info();
      const path = response.url().replace(/^https?:\/\/[^/]+/, "");
      console.log(`REHEARSAL-PAGE ${response.request().method()} ${path} test=${at.file.split("/e2e/").at(-1)}:${at.line} ${at.title}`);
    });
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
