/** @stack real The browser opts in through Dispatch, and the server sends the resulting push. */
import { expect, type Request } from "@playwright/test";
import { createAsk, createIssue, createProject } from "./api";
import {
  alice,
  answer,
  deliverRaw,
  deliverShown,
  newSubscription,
  notifications,
  optInOnDevice,
  pushFor,
  question,
  registered,
  settings,
  ship,
  signIn,
  signInAt,
  stubSubscribe,
  subscriptionCount,
  tags,
  tap,
  title,
} from "./push-browser-fixture";
import { pushTest } from "./push-rig";

pushTest.use({ channel: "chromium" });

pushTest.skip(Boolean(process.env.PLAYWRIGHT_BASE_URL), "this row starts its own keyed server");

function inboxReadKind(request: Request) {
  if (request.method() !== "GET") return undefined;
  const { pathname, searchParams } = new URL(request.url());
  if (pathname === "/api/v1/inbox") return "legacy cleanup";
  if (pathname === "/api/v2/me/inbox") {
    return searchParams.get("shape") === "counts" ? "v2 counts" : "v2 list";
  }
  return undefined;
}

pushTest(
  "a signed-in page with push off has no registered or controlling worker",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      const page = await context.newPage();
      for (let visit = 0; visit < 2; visit++) {
        await page.goto(`${rig.origin}${settings}`);
        const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
        await expect(toggle).toBeEnabled();
        await expect(toggle).not.toBeChecked();
        expect(
          await page.evaluate(async () => ({
            controlling: navigator.serviceWorker.controller !== null,
            registrations: (await navigator.serviceWorker.getRegistrations()).length,
          }))
        ).toEqual({ controlling: false, registrations: 0 });
      }
    } finally {
      await context.close();
    }
  }
);

// SLOW(>=2s): Opens an ask through the real WindowClient.navigate in the tab that registered the worker.
pushTest(
  "a notification tap navigates the original uncontrolled tab to the ask",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      const agent = { as: "agent", baseUrl: rig.origin } as const;
      await createProject({ key: "PUSH", name: "Push tests", default_assignee: alice }, agent);
      const issue = await createIssue({ project: "PUSH", title }, agent);
      const ask = await createAsk(issue.key, { question }, agent);
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      await optInOnDevice(page);
      const worker = await registered(page);
      const navigate = `${rig.origin}/issues/${issue.key}/asks/${ask.id}`;
      const tag = `ask-${ask.id}`;
      await deliverShown(page, worker, {
        web_push: 8030,
        mutable: true,
        notification: {
          title: `${issue.key}: ${title}`,
          body: question,
          tag,
          navigate,
          data: {
            ask_id: ask.id,
            recipient_login: alice,
            waiting: [ask.id],
            complete: true,
            as_of: new Date().toISOString(),
          },
        },
        app_badge: 1,
      });
      await expect.poll(() => tags(worker)).toEqual([tag]);
      expect(await page.evaluate(() => navigator.serviceWorker.controller === null)).toBe(true);
      expect(await tap(worker, tag, true)).toEqual(["focus"]);
      await expect(page).toHaveURL(navigate);
      expect(context.pages()).toEqual([page]);
    } finally {
      await context.close();
    }
  }
);

// SLOW(>=2s): Runs two real sender passes and waits for the Inbox to refresh after an answer.
pushTest(
  "the opt-in shows real pushes, opens an ask, and closes only finished waits",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    const agent = { as: "agent", baseUrl: rig.origin } as const;
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      await context.addInitScript(() => {
        navigator.setAppBadge = async (count) => {
          sessionStorage.setItem("test-ask-badge", String(count));
        };
      });
      const before = await context.request.get(`${rig.origin}/api/v2/me/push`);
      expect(before.status()).toBe(200);
      expect(await before.json()).toEqual({ public_key: rig.applicationServerKey });
      let page = await context.newPage();
      const inboxReads: Request[] = [];
      page.on("request", (request) => {
        if (inboxReadKind(request) !== undefined) inboxReads.push(request);
      });
      const countRead = page.waitForResponse(
        (reply) => reply.ok() && inboxReadKind(reply.request()) === "v2 counts"
      );
      await page.goto(`${rig.origin}${settings}`);
      const toggle = () => page.getByRole("checkbox", { name: "Notify me on this device" });
      await expect(toggle()).toBeEnabled();
      await expect(toggle()).not.toBeChecked();
      expect(await subscriptionCount(rig)).toBe("0");
      const badge = () => page.evaluate(() => sessionStorage.getItem("test-ask-badge"));
      const countReply = await countRead;
      expect(await countReply.json()).toMatchObject({ counts: { asks_waiting: 0 } });
      expect(inboxReads).toContain(countReply.request());
      await expect.poll(badge).toBe("0");

      await toggle().click();
      await expect(toggle()).toBeChecked();
      expect(await subscriptionCount(rig)).toBe("1");
      let worker = await registered(page);
      expect(await page.evaluate(() => localStorage.getItem("dispatch-test-push-key"))).toBe(
        rig.applicationServerKey
      );
      await createProject({ key: "PUSH", name: "Push tests", default_assignee: alice }, agent);
      const issue = await createIssue({ project: "PUSH", title }, agent);
      const readsBeforeFirstAsk = inboxReads.map(inboxReadKind);
      const open = (body: string) =>
        createAsk(
          issue.key,
          { question: body, options: [{ label: ship }, { label: "Wait" }] },
          agent
        );
      const first = await open(question);
      const firstTag = `ask-${first.id}`;
      const navigate = `${rig.origin}/issues/${issue.key}/asks/${first.id}`;
      const firstPush = await pushFor(rig, first.id);
      expect(firstPush.plaintext).not.toHaveProperty("app_badge");
      expect(firstPush.plaintext.notification).not.toHaveProperty("app_badge");
      expect(firstPush.plaintext.notification).toMatchObject({
        title: "Dispatch",
        body: "Open Dispatch to see what needs your attention.",
        navigate: rig.origin,
        tag: "dispatch-push",
        data: { ask_id: first.id, title: `${issue.key}: ${title}`, body: question, navigate },
      });
      await deliverShown(page, worker, firstPush.plaintext, firstTag);
      await expect
        .poll(() => notifications(worker))
        .toEqual([
          {
            actions: [],
            body: question,
            data: { ...firstPush.plaintext.notification.data, navigate },
            tag: firstTag,
            title: `${issue.key}: ${title}`,
          },
        ]);

      const next = await open("Can we ship the second update?");
      const nextTag = `ask-${next.id}`;
      const secondPush = await pushFor(rig, next.id);
      await deliverRaw(worker, secondPush.plaintext);
      await expect.poll(() => tags(worker)).toEqual([firstTag, nextTag].sort());
      await expect.poll(badge).toBe("2");
      const cleanupRead = page.waitForResponse(
        (reply) => reply.ok() && inboxReadKind(reply.request()) === "legacy cleanup"
      );
      await answer(context, rig.origin, first.id);
      await expect.poll(() => tags(worker), { timeout: 10_000 }).toEqual([nextTag]);
      await expect.poll(badge).toBe("1");
      expect(inboxReads).toContain((await cleanupRead).request());

      const { plaintext } = secondPush;
      const snapshotAt = Date.parse(plaintext.notification.data.as_of);
      const {
        title: firstTitle,
        body: firstBody,
        navigate: firstAddress,
        ...firstSnapshot
      } = firstPush.plaintext.notification.data;
      await deliverRaw(worker, {
        ...plaintext,
        notification: {
          title: firstTitle,
          body: firstBody,
          navigate: firstAddress,
          tag: "ask-incomplete",
          data: {
            ...firstSnapshot,
            ask_id: "incomplete",
            as_of: new Date(snapshotAt + 1).toISOString(),
            waiting: [],
            complete: false,
          },
        },
      });
      await expect.poll(() => tags(worker)).toEqual([nextTag, "ask-incomplete"].sort());
      await deliverRaw(worker, {
        ...plaintext,
        notification: {
          ...plaintext.notification,
          data: {
            ...plaintext.notification.data,
            as_of: new Date(snapshotAt + 2).toISOString(),
            waiting: [next.id],
            complete: true,
          },
        },
      });
      await expect.poll(() => tags(worker)).toEqual([nextTag]);

      const nextAddress = `${rig.origin}/issues/${issue.key}/asks/${next.id}`;
      expect(await tap(worker, nextTag)).toEqual(["focus", `navigate ${nextAddress}`]);
      await deliverRaw(worker, secondPush.plaintext);
      await expect.poll(() => tags(worker)).toEqual([nextTag]);
      const readsOnSettings = inboxReads.map(inboxReadKind);
      const listRead = page.waitForResponse(
        (reply) => reply.ok() && inboxReadKind(reply.request()) === "v2 list"
      );
      await page.goto(rig.origin);
      const listReply = await listRead;
      expect(await listReply.json()).toMatchObject({
        items: expect.arrayContaining([
          expect.objectContaining({ ask: expect.objectContaining({ id: next.id }) }),
        ]),
      });
      expect(inboxReads).toContain(listReply.request());
      expect(
        readsBeforeFirstAsk.filter((kind) => kind !== "v2 counts"),
        "Settings reads neither full Inbox route before an ask notice exists"
      ).toEqual([]);
      expect(readsOnSettings, "Settings never opens the mounted full Inbox list").not.toContain(
        "v2 list"
      );
      await page.close();
      expect(await tap(worker, nextTag)).toEqual([`open ${nextAddress}`]);
      const offline = await open("Can we ship without an open Dispatch tab?");
      const offlinePush = await pushFor(rig, offline.id);
      page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      worker = await registered(page);
      await deliverRaw(worker, offlinePush.plaintext);
      const offlineTag = `ask-${offline.id}`;
      await expect.poll(() => tags(worker)).toEqual([offlineTag]);
      await page.close();
      await answer(context, rig.origin, offline.id);
      expect(await tags(worker)).toEqual([offlineTag]);
      page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      worker = await registered(page);
      await expect.poll(() => tags(worker)).toEqual([]);

      const second = await signInAt(browser, rig.origin);
      try {
        const anotherPage = await second.newPage();
        await anotherPage.goto(rig.origin);
        await anotherPage.getByRole("button", { name: "Sign out" }).click();
        await expect(anotherPage.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
      } finally {
        await second.close();
      }
      const generation = await rig.sql(
        "select generation from user_sessions where login = 'alice'"
      );
      expect(Number(generation)).toBeGreaterThan(0);
      await signIn(context, rig.origin);
      await page.reload();
      await expect(toggle()).toBeChecked();
      expect(await rig.sql("select session_generation from push_subscriptions")).toBe(generation);
      await toggle().click();
      await expect(toggle()).not.toBeChecked();
      await expect.poll(() => subscriptionCount(rig)).toBe("0");
      expect(
        await page.evaluate(
          async () =>
            (await (await navigator.serviceWorker.ready).pushManager.getSubscription()) === null
        )
      ).toBe(true);

      await toggle().click();
      await expect(toggle()).toBeChecked();
      const signOutRequests: string[] = [];
      page.on("request", (request) => {
        const path = new URL(request.url()).pathname;
        if (path.startsWith("/api/v2/me/push-subscriptions/") && request.method() === "DELETE") {
          signOutRequests.push("delete");
        }
        if (path === "/auth/logout" && request.method() === "POST") signOutRequests.push("logout");
      });
      await page.getByRole("button", { name: "Sign out" }).click();
      await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
      expect(signOutRequests).toEqual(["delete", "logout"]);
      expect(await subscriptionCount(rig)).toBe("0");
      await signIn(context, rig.origin);
      await page.goto(`${rig.origin}${settings}`);
      await expect(toggle()).toBeEnabled();
      await expect(toggle()).not.toBeChecked();
      expect(await subscriptionCount(rig)).toBe("0");
    } finally {
      await context.close();
    }
  }
);
