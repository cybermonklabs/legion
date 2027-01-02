/** @stack real A list of followers from a Dispatch server with DISPATCH_NATIVE_FOLLOWERS on, over NATS. */
import { randomUUID } from "node:crypto";
import { mkdir } from "node:fs/promises";
import { AGENT_MAY_BE_MISSING } from "@legion/contracts/whole-list";
import { expect, test } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { stackBus } from "./harness-bus";
import { targetedListeners } from "./harness-listeners";
import { stackValue } from "./harness-ports";
import { webDistOf } from "./harness-processes";
import { startHarness } from "./harness-start";
import { openIssueDetails } from "./issue-details";
import { ownServerEnv } from "./own-server-env";
import { withDatabase } from "./pg-url";
import { createServerDatabase, dropDatabase } from "./psql";
import { alice, signInAt } from "./push-browser-fixture";
import { type StandInEnvoy, startStandInEnvoy } from "./stand-in-envoy";

const nativeTest = test.extend<{ native: { envoy: StandInEnvoy; origin: string } }>({
  native: [
    // biome-ignore lint/correctness/noEmptyPattern: Playwright reads a fixture's needs from this pattern.
    async ({}, use, info) => {
      const stack = stackValue(process.env, "DATABASE_URL");
      if (stack === undefined) throw new Error("The stack names no DATABASE_URL");
      const listener = targetedListeners().find((row) => row.key === "dispatch");
      if (listener === undefined) throw new Error("The test needs a local Dispatch server");
      const name = `native_${randomUUID().replaceAll("-", "_")}`;
      const stops: (() => Promise<void>)[] = [() => dropDatabase(stack, name)];
      await mkdir(info.outputDir, { recursive: true });
      await createServerDatabase(stack, name);
      try {
        const bus = await stackBus({ dir: info.outputPath("bus") }).start(0, info.outputDir);
        stops.unshift(bus.stop);
        const envoy = await startStandInEnvoy(bus.url);
        stops.unshift(envoy.stop);
        const server = await startHarness({
          env: {
            ...ownServerEnv(withDatabase(stack, name)),
            DISPATCH_E2E_NATIVE_FOLLOWERS: "1",
            DISPATCH_E2E_NATS_URLS: bus.url,
            DISPATCH_E2E_SERVER_WEB_DIST: webDistOf("a"),
          },
          listeners: [listener],
          logDir: info.outputDir,
        });
        stops.unshift(() => server.stop());
        await use({ envoy, origin: `http://127.0.0.1:${server.env.DISPATCH_E2E_PORT}` });
      } finally {
        for (const stop of stops) await stop();
      }
    },
    { timeout: 600_000 },
  ],
});

nativeTest.skip(Boolean(process.env.PLAYWRIGHT_BASE_URL), "this test starts its own server");

// SLOW(>=2s): Boots a NATS server and a second Dispatch server.
nativeTest(
  "an issue lists an agent that only Envoy's fan-out names, and says when one may be missing",
  async ({ browser, native: { envoy, origin } }) => {
    const agent = { as: "agent", baseUrl: origin } as const;
    const title = "Native reviewer (e2e)";
    const context = await signInAt(browser, origin);
    try {
      await createProject({ key: "CORE", name: "Core", default_assignee: alice }, agent);
      const issue = await createIssue({ project: "CORE", title: "Who follows natively" }, agent);
      await envoy.follow({
        session: "e2e-native-reviewer",
        title,
        topics: [`notifications.dispatch.issue.${issue.key}.>`],
      });
      const page = await context.newPage();
      const open = async (count: string) => {
        await page.goto(`${origin}/issues/${issue.key}`);
        await openIssueDetails(page);
        await page.getByRole("button", { exact: true, name: `Subscribers: ${count}` }).click();
        return page.getByRole("region", { name: "Subscribed agents" });
      };
      const whole = await open("1");
      await expect(whole.getByText(title, { exact: true })).toBeVisible();
      await expect(whole.getByText(AGENT_MAY_BE_MISSING)).toHaveCount(0);

      envoy.loseOneList();
      const short = await open("1 or more");
      await expect(short.getByText(title, { exact: true })).toBeVisible();
      await expect(short.getByText(AGENT_MAY_BE_MISSING)).toBeVisible();
    } finally {
      await context.close();
    }
  }
);
