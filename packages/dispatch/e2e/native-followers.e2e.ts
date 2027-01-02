/** @stack real A list of followers from a Dispatch server with DISPATCH_NATIVE_FOLLOWERS on, over NATS. */
import { randomUUID } from "node:crypto";
import { mkdir } from "node:fs/promises";
import { AGENT_MAY_BE_MISSING } from "@legion/contracts/whole-list";
import { expect, type Page, test } from "@playwright/test";

import {
  createAsk,
  createIssue,
  createProject,
  createProjectDocument,
  devSignInPath,
} from "./api";
import { keepTodaysConversation } from "./conversation-option";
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

nativeTest("pictures", async ({ browser, native: { envoy, origin } }) => {
  nativeTest.setTimeout(900_000);
  const agent = { as: "agent", baseUrl: origin } as const;
  const lead = { id: "e2e-native-lead", kind: "session" as const };
  await (await signInAt(browser, origin)).close();
  await createProject({ key: "LIVE", name: "Live", default_assignee: alice }, agent);
  const issue = await createIssue(
    { body: "Three agents follow this issue.", project: "LIVE", title: "Release plan for the spring" },
    agent
  );
  const bare = await createIssue({ project: "LIVE", title: "Broken link in the handbook" }, agent);
  const crowded = await createIssue({ project: "LIVE", title: "Weekly capacity review" }, agent);
  const notes = await createProjectDocument(
    "LIVE",
    { content: "# Notes\n\nThree agents follow this document.\n", name: "Notes" },
    agent
  );
  const made = notes as { artifact?: { slug: string }; slug?: string };
  const slug = made.slug ?? made.artifact?.slug;
  const topics = [
    `notifications.dispatch.issue.${issue.key}.>`,
    `notifications.dispatch.document.LIVE.${slug}.>`,
    `notifications.dispatch.issue.${crowded.key}.>`,
  ];
  for (const [session, title] of [
    ["e2e-native-planner", "Planner"],
    ["e2e-native-reviewer", "Native reviewer"],
    ["e2e-native-writer", "Writer"],
  ] as const) {
    await envoy.follow({ session, title, topics });
  }
  for (let more = 1; more <= 22; more += 1) {
    await envoy.follow({ session: `e2e-native-zz-${100 + more}`, title: `Agent ${more}`, topics: topics.slice(2) });
  }
  await envoy.follow({ session: lead.id, title: "Lead", topics: ["notifications.dispatch.project.LIVE.none"] });
  const input = { options: [{ label: "The first" }, { label: "The second" }], question: "Which of the two drafts do we keep?" };
  const ask = await createAsk(issue.key, input, { ...agent, actor: lead });
  const bareAsk = await createAsk(bare.key, input, { ...agent, actor: lead });

  const at = async (width: number, outline = false) => {
    const context = await browser.newContext({
      hasTouch: width < 768,
      isMobile: width < 768,
      locale: "en-US",
      timezoneId: "UTC",
      viewport: { height: 900, width },
    });
    const signed = await context.request.get(`${origin}${devSignInPath("alice")}`, { maxRedirects: 0 });
    expect(signed.status()).toBe(302);
    await keepTodaysConversation(context, "alice");
    await context.addInitScript(
      (choice) => localStorage.setItem("dispatch.issue.page:alice", choice),
      outline ? "outline" : "tabs"
    );
    const page = await context.newPage();
    page.setDefaultTimeout(12_000);
    return { close: () => context.close(), page };
  };
  const shot = async (page: Page, name: string) => {
    await page.waitForTimeout(1500);
    const note = page.getByText(AGENT_MAY_BE_MISSING).first();
    if (await note.count()) await note.scrollIntoViewIfNeeded();
    const wide = await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth
    );
    const list = await page.getByRole("region", { name: "Subscribed agents" }).allInnerTexts();
    const alerts = await page.getByRole("alert").allInnerTexts();
    console.log(
      `SEEN ${name} | sentences ${await page.getByText(AGENT_MAY_BE_MISSING).count()} | list ${JSON.stringify(list)} | alerts ${JSON.stringify(alerts)} | overflow px ${wide}`
    );
    const bytes = (await page.screenshot()).toString("base64");
    for (let from = 0; from < bytes.length; from += 4000) {
      console.log(`PICTURE ${name} ${bytes.slice(from, from + 4000)}`);
    }
  };
  const failed: string[] = [];
  const step = async (name: string, width: number, outline: boolean, work: (page: Page) => Promise<void>) => {
    const { close, page } = await at(width, outline);
    try {
      await work(page);
    } catch (error) {
      failed.push(`${name}: ${String(error).slice(0, 900)}`);
    }
    await shot(page, failed.some((one) => one.startsWith(`${name}:`)) ? `failed-${name}` : name);
    await close();
  };
  const openIssue = async (page: Page, key: string, count: string) => {
    await page.goto(`${origin}/issues/${key}`);
    await openIssueDetails(page);
    await page.getByRole("button", { exact: true, name: `Subscribers: ${count}` }).click();
  };
  const openReaches = async (page: Page, id: string) => {
    await page.goto(`${origin}/?item=${id}&assignee=everyone`);
    const reaches = page.locator("[data-ask-reaches]").first();
    await expect(reaches.locator("[data-reach-count]")).not.toHaveAttribute("data-reach-count", "");
    console.log(`SEEN reaches ${JSON.stringify(await reaches.innerText())}`);
    await reaches.click();
  };

  await step("issue-whole-1280", 1280, false, (page) => openIssue(page, issue.key, "3"));
  envoy.loseOneList();
  for (const width of [1280, 390]) {
    await step(`issue-${width}`, width, false, (page) => openIssue(page, issue.key, "3 or more"));
    await step(`document-${width}`, width, false, async (page) => {
      await page.goto(`${origin}/projects/LIVE/documents/${slug}`);
      await page.getByRole("region", { name: "Subscribed agents" }).waitFor();
    });
    await step(`question-${width}`, width, false, (page) => openReaches(page, ask.id));
    await step(`issue-outline-${width}`, width, true, async (page) => {
      await page.goto(`${origin}/issues/${crowded.key}`);
      await page.locator("[data-issue-page]").first().waitFor();
      await page.waitForTimeout(2000);
      const row = page.getByRole("button", { name: /^Subscribers: ?25 or more/ }).first();
      for (let press = 0; press < 4 && !(await row.isVisible()); press += 1) {
        await page.keyboard.press("Shift+M");
        await page.waitForTimeout(1500);
        const details = page.getByRole("button", { name: /^Details/ }).first();
        if (!(await row.isVisible()) && (await details.count())) await details.click();
        await page.waitForTimeout(1500);
      }
      await row.click();
    });
  }
  await step("issue-empty-1280", 1280, false, (page) => openIssue(page, bare.key, "unknown"));
  await step("question-empty-1280", 1280, false, (page) => openReaches(page, bareAsk.id));
  await step("question-empty-unfollowed-390", 390, false, async (page) => {
    await openReaches(page, bareAsk.id);
    await page.getByRole("button", { exact: true, name: "Unfollow" }).first().click();
    const dialog = page.getByRole("dialog", { name: "Unfollow" });
    console.log(`SEEN dialog ${JSON.stringify(await dialog.innerText())}`);
    await dialog.getByRole("button", { name: "Confirm" }).click();
    await expect(page.locator("[data-ask-reaches] [data-reach-count]").first()).toHaveAttribute("data-reach-count", "?");
  });
  envoy.silenceOneSlice();
  await step("issue-503-1280", 1280, false, async (page) => {
    await page.goto(`${origin}/issues/${issue.key}`);
    await page.getByText(/Envoy did not answer/).first().waitFor();
  });
  await step("document-503-1280", 1280, false, async (page) => {
    await page.goto(`${origin}/projects/LIVE/documents/${slug}`);
    await page.getByText(/Envoy did not answer/).first().waitFor();
  });
  console.log(`SEEN failed ${JSON.stringify(failed)}`);
});
