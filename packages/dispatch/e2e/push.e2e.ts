/** @stack real The browser opts in through Dispatch, and the server sends the resulting push. */
import { createECDH } from "node:crypto";
import { mkdir, readdir, readFile, symlink, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Page,
  type Worker,
} from "@playwright/test";

import { createAsk, createIssue, createProject, devSignInPath } from "./api";
import type { FakePush, FakePushSubscription } from "./fake-push";
import { webDistOf } from "./harness-processes";
import { type PushRig, pushTest } from "./push-rig";
import { failBuildScript } from "./shell";

const alice = "alice";
const settings = "/settings";
const question = "Can we ship the update?";
const ship = "Ship";
const title = "New release";

pushTest.skip(Boolean(process.env.PLAYWRIGHT_BASE_URL), "this row starts its own keyed server");

async function signIn(context: BrowserContext, origin: string) {
  const response = await context.request.get(new URL(devSignInPath(alice), origin).href, {
    maxRedirects: 0,
  });
  expect(response.status(), await response.text()).toBe(302);
}

async function waitForRegistration(page: Page): Promise<void> {
  // Playwright's waitForFunction treats the predicate's Promise as truthy, not its result.
  await expect
    .poll(
      () =>
        page.evaluate(async () => {
          const worker = (await navigator.serviceWorker.getRegistration("/"))?.active;
          return worker?.state === "activated" && worker.scriptURL.endsWith("/sw.js");
        }),
      { timeout: 10_000 }
    )
    .toBe(true);
}

// Push delivery addresses an active registration even when no document is controlled.
async function registered(page: Page): Promise<Worker> {
  await waitForRegistration(page);
  const context = page.context();
  const script = new URL("/sw.js", page.url()).href;
  const isDispatchWorker = (worker: Worker) => worker.url() === script;
  return (
    context.serviceWorkers().find(isDispatchWorker) ??
    context.waitForEvent("serviceworker", { predicate: isDispatchWorker, timeout: 10_000 })
  );
}

async function controlledPage(page: Page): Promise<void> {
  await waitForRegistration(page);
  if (!(await page.evaluate(() => navigator.serviceWorker.controller !== null))) {
    // An active worker without clients.claim() needs a fresh document to control it.
    const url = page.url();
    await page.goto("about:blank");
    await page.goto(url);
  }
  await expect
    .poll(() => page.evaluate(() => navigator.serviceWorker.controller?.scriptURL))
    .toBe(new URL("/sw.js", page.url()).href);
}

async function deliver(page: Page, push: unknown) {
  const cdp = await page.context().newCDPSession(page);
  try {
    const origin = new URL(page.url()).origin;
    const { promise, resolve } = Promise.withResolvers<string>();
    cdp.on("ServiceWorker.workerRegistrationUpdated", ({ registrations }) => {
      const registration = registrations.find(
        (row) => row.scopeURL === `${origin}/` && !row.isDeleted
      );
      if (registration !== undefined) resolve(registration.registrationId);
    });
    await cdp.send("ServiceWorker.enable");
    const registrationId = await promise;
    await cdp.send("ServiceWorker.deliverPushMessage", {
      data: JSON.stringify(push),
      origin,
      registrationId,
    });
  } finally {
    await cdp.detach();
  }
}

interface Shown {
  readonly title: string;
  readonly tag: string;
  readonly body: string;
  readonly data: unknown;
  readonly actions: readonly { action: string; title: string; icon?: string }[];
}

function notifications(worker: Worker): Promise<Shown[]> {
  return worker.evaluate(async () => {
    const scope = self as unknown as { registration: ServiceWorkerRegistration };
    return (await scope.registration.getNotifications()).map((row) => ({
      actions: Reflect.get(row, "actions"),
      body: row.body,
      data: row.data,
      tag: row.tag,
      title: row.title,
    }));
  });
}

function tags(worker: Worker): Promise<string[]> {
  return notifications(worker).then((rows) => rows.map((row) => row.tag).sort());
}

async function tap(worker: Worker, tag: string, realNavigate = false): Promise<string[]> {
  return worker.evaluate(
    async ({ tag, realNavigate }) => {
      type TestClient = {
        focus(): Promise<TestClient>;
        navigate(address: string): Promise<TestClient>;
      };
      type TestClients = {
        matchAll(options: object): Promise<TestClient[]>;
        openWindow(address: string): Promise<TestClient | null>;
      };
      type ClickEvent = Event & { waitUntil(work: Promise<unknown>): void };
      const scope = self as unknown as {
        clients: TestClients;
        registration: ServiceWorkerRegistration;
        dispatchEvent(event: Event): boolean;
        NotificationEvent: new (
          name: string,
          options: { notification: Notification }
        ) => ClickEvent;
      };
      const [notification] = await scope.registration.getNotifications({ tag });
      if (notification === undefined) throw new Error(`No notification with tag ${tag}`);
      const calls: string[] = [];
      const [client] = await scope.clients.matchAll({ type: "window", includeUncontrolled: true });
      const clientsPrototype = Object.getPrototypeOf(scope.clients) as TestClients;
      const open = clientsPrototype.openWindow;
      clientsPrototype.openWindow = async (address) => {
        calls.push(`open ${address}`);
        return null;
      };
      const clientPrototype = client ? (Object.getPrototypeOf(client) as TestClient) : undefined;
      const focus = clientPrototype?.focus;
      const navigate = clientPrototype?.navigate;
      if (clientPrototype && client) {
        clientPrototype.focus = async () => {
          calls.push("focus");
          return client;
        };
        if (!realNavigate) {
          clientPrototype.navigate = async (address) => {
            calls.push(`navigate ${address}`);
            return client;
          };
        }
      }
      try {
        const event = new scope.NotificationEvent("notificationclick", { notification });
        const work: Promise<unknown>[] = [];
        event.waitUntil = (promise) => work.push(promise);
        scope.dispatchEvent(event);
        await Promise.all(work);
        return calls;
      } finally {
        clientsPrototype.openWindow = open;
        if (clientPrototype && focus && navigate) {
          clientPrototype.focus = focus;
          clientPrototype.navigate = navigate;
        }
      }
    },
    { tag, realNavigate }
  );
}

async function signInAt(browser: Browser, origin: string): Promise<BrowserContext> {
  const context = await browser.newContext();
  try {
    await signIn(context, origin);
    return context;
  } catch (error) {
    await context.close();
    throw error;
  }
}

async function newSubscription(push: string): Promise<FakePushSubscription> {
  const response = await fetch(`${push}/__fixture/subscriptions`, { method: "POST" });
  expect(response.status).toBe(201);
  return response.json();
}

async function stubSubscribe(
  context: BrowserContext,
  subscription: FakePushSubscription,
  previous?: FakePushSubscription
) {
  await context.addInitScript(
    ({ subscription, previous }) => {
      const slot = "dispatch-test-push-endpoint";
      const keySlot = "dispatch-test-push-key";
      const decode = (encoded: string) =>
        Uint8Array.from(atob(encoded.replaceAll("-", "+").replaceAll("_", "/")), (c) =>
          c.charCodeAt(0)
        ).buffer;
      const current = (): PushSubscription | null => {
        const endpoint = localStorage.getItem(slot);
        const stored = endpoint === subscription.endpoint ? subscription : previous;
        if (!stored || stored.endpoint !== endpoint) return null;
        const key = localStorage.getItem(keySlot);
        return {
          endpoint,
          expirationTime: null,
          options: { userVisibleOnly: true, applicationServerKey: key ? decode(key) : null },
          toJSON: () => stored,
          getKey: (name) => decode(stored.keys[name]),
          unsubscribe: async () => {
            localStorage.removeItem(slot);
            localStorage.removeItem(keySlot);
            return true;
          },
        };
      };
      PushManager.prototype.getSubscription = async () => current();
      PushManager.prototype.subscribe = async (options) => {
        const key = options?.applicationServerKey;
        if (
          options?.userVisibleOnly !== true ||
          !(key instanceof Uint8Array || key instanceof ArrayBuffer)
        ) {
          throw new Error("Dispatch did not subscribe with the application server key");
        }
        const bytes = key instanceof Uint8Array ? key : new Uint8Array(key);
        localStorage.setItem(
          keySlot,
          btoa(String.fromCharCode(...bytes))
            .replaceAll("+", "-")
            .replaceAll("/", "_")
            .replace(/=+$/u, "")
        );
        localStorage.setItem(slot, subscription.endpoint);
        const created = current();
        if (!created) throw new Error("The new fixture subscription was not stored");
        return created;
      };
    },
    { subscription, previous }
  );
}

function received(push: string): Promise<FakePush[]> {
  return fetch(`${push}/__fixture/requests`).then((answer) => {
    if (!answer.ok) throw new Error(`The fake push service answered ${answer.status}`);
    return answer.json();
  });
}

async function pushFor(rig: PushRig, askID: string): Promise<FakePush> {
  let sent: FakePush | undefined;
  await expect
    .poll(
      async () => {
        sent = (await received(rig.push)).find(
          (entry) => entry.plaintext.dispatch.ask_id === askID
        );
        return sent?.plaintext.dispatch.ask_id;
      },
      { timeout: 10_000 }
    )
    .toBe(askID);
  if (sent === undefined) throw new Error(`No push for ${askID}`);
  return sent;
}

async function answer(context: BrowserContext, origin: string, id: string) {
  const response = await context.request.post(`${origin}/api/v1/asks/${id}/answer`, {
    data: { expected_edited_at: null, selected: [ship] },
    headers: { Origin: origin },
  });
  expect(response.ok(), await response.text()).toBe(true);
}

const subscriptionCount = (rig: PushRig) => rig.sql("select count(*) from push_subscriptions");

// SLOW(>=2s): Opens an ask through the real WindowClient.navigate in the tab that registered the worker.
pushTest(
  "a notification tap navigates the original uncontrolled tab to the ask",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      const agent = { as: "agent", baseUrl: rig.origin } as const;
      await createProject({ key: "PUSH", name: "Push tests", default_assignee: alice }, agent);
      const issue = await createIssue({ project: "PUSH", title }, agent);
      const ask = await createAsk(issue.key, { question }, agent);
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      const worker = await registered(page);
      const navigate = `${rig.origin}/issues/${issue.key}/asks/${ask.id}`;
      const tag = `ask-${ask.id}`;
      await deliver(page, {
        web_push: 8030,
        mutable: true,
        notification: { title: `${issue.key}: ${title}`, body: question, tag, navigate },
        app_badge: 1,
        dispatch: { ask_id: ask.id, waiting: [ask.id], complete: true },
      });
      await expect.poll(() => tags(worker)).toEqual([tag]);
      expect(await page.evaluate(() => navigator.serviceWorker.controller === null)).toBe(true);
      // A synthetic click cannot focus a window, but navigation itself is Chromium's real operation.
      expect(await tap(worker, tag, true)).toEqual(["focus"]);
      await expect(page).toHaveURL(navigate);
      expect(context.pages()).toEqual([page]);
    } finally {
      await context.close();
    }
  }
);

for (const stage of ["on page start", "on opt-in"]) {
  // SLOW(>=2s): Replaces a stored endpoint through the real subscription routes.
  pushTest(
    `a subscription made with an old application key is replaced ${stage}`,
    async ({ browser, rig }) => {
      const context = await signInAt(browser, rig.origin);
      try {
        await context.grantPermissions(["notifications"], { origin: rig.origin });
        const previous = await newSubscription(rig.push);
        const replacement = await newSubscription(rig.push);
        await stubSubscribe(context, replacement, previous);
        const stored = await context.request.post(`${rig.origin}/api/v2/me/push-subscriptions`, {
          data: { ...previous, device_label: "Old device" },
          headers: { Origin: rig.origin },
        });
        expect(stored.status(), await stored.text()).toBe(200);
        const remembered = {
          origin: rig.origin,
          endpoint: previous.endpoint,
          key: createECDH("prime256v1").generateKeys().toString("base64url"),
        };
        const setOldKey = ({ origin, endpoint, key }: typeof remembered) => {
          if (location.origin === origin) {
            localStorage.setItem("dispatch-test-push-endpoint", endpoint);
            localStorage.setItem("dispatch-test-push-key", key);
          }
        };
        if (stage === "on page start") {
          await context.addInitScript(setOldKey, remembered);
          const prepare = await context.newPage();
          await prepare.goto(`${rig.origin}/push-label.js`);
          await prepare.evaluate(async () => {
            const script = "/push-label.js";
            await import(script);
            const scope: typeof globalThis & {
              dispatchPushLabel?: {
                write(record: { login: string; label: string }): Promise<void>;
              };
            } = globalThis;
            if (!scope.dispatchPushLabel) throw new Error("The device storage script did not load");
            await scope.dispatchPushLabel.write({ login: "alice", label: "Old device" });
          });
          await prepare.close();
        }
        const page = await context.newPage();
        await page.goto(`${rig.origin}${settings}`);
        const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
        if (stage === "on opt-in") {
          await expect(toggle).toBeEnabled();
          await expect(toggle).not.toBeChecked();
          await page.evaluate(setOldKey, remembered);
          await toggle.click();
        }
        await expect(toggle).toBeChecked();
        expect(await rig.sql("select endpoint from push_subscriptions")).toBe(replacement.endpoint);
        expect(await page.evaluate(() => localStorage.getItem("dispatch-test-push-key"))).toBe(
          rig.applicationServerKey
        );
      } finally {
        await context.close();
      }
    }
  );
}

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
      const inboxReads: string[] = [];
      page.on("request", (request) => {
        if (new URL(request.url()).pathname === "/api/v1/inbox") inboxReads.push(request.url());
      });
      await page.goto(`${rig.origin}${settings}`);
      let worker = await registered(page);
      const toggle = () => page.getByRole("checkbox", { name: "Notify me on this device" });
      await expect(toggle()).toBeEnabled();
      await expect(toggle()).not.toBeChecked();
      expect(await subscriptionCount(rig)).toBe("0");
      const badge = () => page.evaluate(() => sessionStorage.getItem("test-ask-badge"));
      await expect.poll(badge).toBe("0");

      await toggle().click();
      await expect(toggle()).toBeChecked();
      expect(await subscriptionCount(rig)).toBe("1");
      expect(await page.evaluate(() => localStorage.getItem("dispatch-test-push-key"))).toBe(
        rig.applicationServerKey
      );
      await createProject({ key: "PUSH", name: "Push tests", default_assignee: alice }, agent);
      const issue = await createIssue({ project: "PUSH", title }, agent);
      // The first sender pass sees the new device while there is nothing waiting on it.
      await expect
        .poll(
          () => rig.sql("select count(*) from push_subscriptions where noticed_at is not null"),
          { timeout: 10_000 }
        )
        .toBe("1");
      expect(inboxReads).toEqual([]);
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
      await deliver(page, firstPush.plaintext);
      await expect
        .poll(() => notifications(worker))
        .toEqual([
          {
            actions: [],
            body: question,
            data: { navigate },
            tag: firstTag,
            title: `${issue.key}: ${title}`,
          },
        ]);

      const next = await open("Can we ship the second update?");
      const nextTag = `ask-${next.id}`;
      const secondPush = await pushFor(rig, next.id);
      await deliver(page, secondPush.plaintext);
      await expect.poll(() => tags(worker)).toEqual([firstTag, nextTag].sort());
      await expect.poll(badge).toBe("2");
      await answer(context, rig.origin, first.id);
      await expect.poll(() => tags(worker), { timeout: 10_000 }).toEqual([nextTag]);
      await expect.poll(badge).toBe("1");

      const { plaintext } = secondPush;
      await deliver(page, {
        ...plaintext,
        dispatch: { ...plaintext.dispatch, waiting: [], complete: false },
        notification: { ...plaintext.notification, tag: "ask-incomplete" },
      });
      await expect.poll(() => tags(worker)).toEqual([nextTag, "ask-incomplete"].sort());
      await deliver(page, {
        ...plaintext,
        dispatch: { ...plaintext.dispatch, waiting: [next.id], complete: true },
      });
      await expect.poll(() => tags(worker)).toEqual([nextTag]);

      const nextAddress = `${rig.origin}/issues/${issue.key}/asks/${next.id}`;
      expect(await tap(worker, nextTag)).toEqual(["focus", `navigate ${nextAddress}`]);
      await deliver(page, secondPush.plaintext);
      await expect.poll(() => tags(worker)).toEqual([nextTag]);
      await page.close();
      expect(await tap(worker, nextTag)).toEqual([`open ${nextAddress}`]);
      const offline = await open("Can we ship without an open Dispatch tab?");
      const offlinePush = await pushFor(rig, offline.id);
      page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      worker = await registered(page);
      await deliver(page, offlinePush.plaintext);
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

// SLOW(>=2s): Two people sign in to the same browser.
pushTest(
  "acceptance: a second person must opt in on a shared browser",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
      await toggle.click();
      await expect(toggle).toBeChecked();
      expect(await rig.sql("select login from push_subscriptions")).toBe("alice");

      await page.getByRole("button", { name: "Sign out" }).click();
      await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
      expect(await subscriptionCount(rig)).toBe("0");
      const response = await context.request.get(new URL(devSignInPath("bob"), rig.origin).href, {
        maxRedirects: 0,
      });
      expect(response.status(), await response.text()).toBe(302);
      await page.goto(`${rig.origin}${settings}`);
      await expect(toggle).toBeEnabled();
      const subscriptions = await rig.sql(
        "select coalesce(string_agg(login, ','), '') from push_subscriptions"
      );
      expect.soft(subscriptions).toBe("");
      await expect(toggle).not.toBeChecked();
      expect(
        await page.evaluate(
          async () =>
            (await (await navigator.serviceWorker.ready).pushManager.getSubscription())?.endpoint ??
            null
        )
      ).toBeNull();
      expect(await recordedEnrollment(page)).toBeNull();
      await toggle.click();
      await expect(toggle).toBeChecked();
      expect(await rig.sql("select login from push_subscriptions")).toBe("bob");
    } finally {
      await context.close();
    }
  }
);

// SLOW(>=2s): A session changes without running this browser's sign-out cleanup.
pushTest(
  "a different login deactivates the previous person's browser endpoint",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      const original = await newSubscription(rig.push);
      await stubSubscribe(context, original);
      let page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      const toggle = () => page.getByRole("checkbox", { name: "Notify me on this device" });
      await toggle().click();
      await expect(toggle()).toBeChecked();
      const replaced = await newSubscription(rig.push);
      const worker = await registered(page);
      const response = await context.request.get(new URL(devSignInPath("bob"), rig.origin).href, {
        maxRedirects: 0,
      });
      expect(response.status(), await response.text()).toBe(302);
      // Exercise the old enrollment under Bob's cookie before his page can clear it.
      await renewInWorker(worker, replaced);
      expect(await rig.sql("select login || '|' || endpoint from push_subscriptions")).toBe(
        `alice|${original.endpoint}`
      );
      await page.close();
      page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      await expect(toggle()).toBeEnabled();
      await expect(toggle()).not.toBeChecked();
      expect(
        await page.evaluate(async () => {
          const registration = await navigator.serviceWorker.ready;
          return (await registration.pushManager.getSubscription())?.endpoint ?? null;
        })
      ).toBeNull();
      expect(await recordedEnrollment(page)).toBeNull();
      expect(await rig.sql("select login || '|' || endpoint from push_subscriptions")).toBe(
        `alice|${original.endpoint}`
      );
      await signIn(context, rig.origin);
      await page.reload();
      await expect(toggle()).toBeEnabled();
      await expect(toggle()).not.toBeChecked();
    } finally {
      await context.close();
    }
  }
);

async function recordedEnrollment(page: Page): Promise<unknown> {
  return page.evaluate(async () => {
    const script = "/push-label.js";
    await import(script);
    const scope: typeof globalThis & { dispatchPushLabel?: { read(): Promise<unknown> } } =
      globalThis;
    if (!scope.dispatchPushLabel) throw new Error("The device storage script did not load");
    return scope.dispatchPushLabel.read();
  });
}

async function renewInWorker(worker: Worker, replacement: FakePushSubscription): Promise<void> {
  await worker.evaluate(async (subscription) => {
    const event = new Event("pushsubscriptionchange");
    const waits: Promise<unknown>[] = [];
    Object.assign(event, {
      newSubscription: { toJSON: () => subscription },
      waitUntil: (work: Promise<unknown>) => waits.push(work),
    });
    self.dispatchEvent(event);
    if (waits.length !== 1) throw new Error("Expected the worker to handle subscription renewal");
    await Promise.all(waits);
  }, replacement);
}

// SLOW(>=2s): Waits for the Settings page to read its server key and settle the refused press.
pushTest(
  "permission refused leaves the device off and stores nothing",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.addInitScript(() => {
        Notification.requestPermission = () => {
          const answer = Promise.withResolvers<NotificationPermission>();
          window.addEventListener("test-refuse-notifications", () => answer.resolve("denied"), {
            once: true,
          });
          sessionStorage.setItem("test-push-permission-requested", "yes");
          return answer.promise;
        };
      });
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
      await expect(toggle).toBeEnabled();
      await toggle.click();
      await expect
        .poll(() => page.evaluate(() => sessionStorage.getItem("test-push-permission-requested")))
        .toBe("yes");
      const locks = await page.evaluate(() => navigator.locks.query());
      expect(locks.held?.map(({ name }) => name)).not.toContain("dispatch-push");
      await page.evaluate(() => window.dispatchEvent(new Event("test-refuse-notifications")));
      await expect(page.getByText(/notification permission was refused/i)).toBeVisible();
      await expect(toggle).not.toBeChecked();
      expect(await subscriptionCount(rig)).toBe("0");
    } finally {
      await context.close();
    }
  }
);

// SLOW(>=2s): Waits for the first opt-in refusal and for the subsequent rollout's off response.
pushTest(
  "a server refusal leaves the checkbox off and a disabled server hides it",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      const page = await context.newPage();
      let off = false;
      await page.route("**/api/v2/me/push-subscriptions", (route) =>
        route.fulfill({
          status: off ? 404 : 400,
          json: off
            ? { code: "PUSH_OFF", error: "Push is off" }
            : { code: "PUSH_ENDPOINT_REFUSED", error: "This push endpoint is not allowed" },
        })
      );
      await page.goto(`${rig.origin}${settings}`);
      const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
      await toggle.click();
      await expect(page.getByText("This push endpoint is not allowed")).toBeVisible();
      await expect(toggle).not.toBeChecked();
      expect(await subscriptionCount(rig)).toBe("0");
      off = true;
      await toggle.click();
      await expect(page.getByRole("heading", { name: "Phone notifications" })).toHaveCount(0);
    } finally {
      await context.close();
    }
  }
);

pushTest.describe("behind a cookie gate", () => {
  pushTest.use({ requireSessionCookie: true });

  // SLOW(>=2s): The browser registers, updates, and replaces its endpoint against the protected origin.
  pushTest(
    "the background worker registers, updates and renews with the session cookie",
    async ({ browser, rig }) => {
      const gate = rig.cookieGate;
      if (!gate) throw new Error("The protected row has no cookie gate");
      const anonymous = await fetch(`${rig.origin}/sw.js`, { redirect: "manual" });
      expect(anonymous.status).toBe(302);
      expect(gate.workerLoads).toEqual([false]);
      const context = await signInAt(browser, rig.origin);
      try {
        await context.grantPermissions(["notifications"], { origin: rig.origin });
        await stubSubscribe(context, await newSubscription(rig.push));
        const page = await context.newPage();
        await page.goto(`${rig.origin}${settings}`);
        await waitForRegistration(page);
        expect(gate.workerLoads.slice(1)).toContain(true);
        const registrations = gate.workerLoads.length;
        await page.evaluate(async () => {
          const registration = await navigator.serviceWorker.ready;
          await registration.update();
        });
        expect(gate.workerLoads.length).toBeGreaterThan(registrations);
        expect(gate.workerLoads.slice(1).every(Boolean)).toBe(true);
        const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
        await toggle.click();
        await expect(toggle).toBeChecked();
        const name = await rig.sql("select device_label from push_subscriptions");
        expect(name).not.toBe("");

        const replacement = await newSubscription(rig.push);
        const worker = await registered(page);
        await renewInWorker(worker, replacement);
        expect(
          await rig.sql(
            `select device_label from push_subscriptions where endpoint = '${replacement.endpoint}'`
          )
        ).toBe(name);
        await page.evaluate((subscription) => {
          const existing = PushManager.prototype.getSubscription;
          PushManager.prototype.getSubscription = async function () {
            const original = await existing.call(this);
            if (!original) return null;
            return {
              expirationTime: original.expirationTime,
              options: original.options,
              getKey: (name) => original.getKey(name),
              toJSON: () => subscription,
              unsubscribe: () => original.unsubscribe(),
              endpoint: subscription.endpoint,
            };
          };
        }, replacement);
        expect(await subscriptionCount(rig)).toBe("2");
        await toggle.click();
        await expect(toggle).not.toBeChecked();
        await expect.poll(() => subscriptionCount(rig)).toBe("0");
      } finally {
        await context.close();
      }
    }
  );

  // SLOW(>=2s): Restarts the real server with a second web build before exercising chunk recovery.
  pushTest(
    "a controlling worker serves no requests and leaves deployment recovery alone",
    async ({ browser, rig }, info) => {
      const context = await signInAt(browser, rig.origin);
      try {
        const page = await context.newPage();
        await page.goto(`${rig.origin}${settings}`);
        await controlledPage(page);
        const responses: { path: string; fromWorker: boolean }[] = [];
        page.on("response", (response) => {
          responses.push({
            path: new URL(response.url()).pathname,
            fromWorker: response.fromServiceWorker(),
          });
        });
        const source = webDistOf("a");
        const dest = info.outputPath("next-web-build");
        const index = await readFile(join(source, "index.html"), "utf8");
        const entry = /\/assets\/index-[\w-]+\.js/u.exec(index)?.[0];
        if (!entry) throw new Error("The running build names no entry chunk");
        const nextEntry = "/assets/index-push-next.js";
        await mkdir(dest);
        await writeFile(join(dest, "index.html"), index.replaceAll(entry, nextEntry));
        await mkdir(join(dest, "assets"));
        for (const asset of await readdir(join(source, "assets"))) {
          await symlink(
            join(source, "assets", asset),
            join(dest, "assets", asset === basename(entry) ? basename(nextEntry) : asset)
          );
        }
        await symlink(join(source, "sw.js"), join(dest, "sw.js"));
        await symlink(join(source, "push-label.js"), join(dest, "push-label.js"));
        // Dispatch reads the entry name at boot. The tab keeps running A until the failed chunk reloads it.
        await rig.restart(dest);
        await page.clock.setFixedTime(Date.now() + 61_000);
        await page.evaluate(() => window.dispatchEvent(new Event("focus")));
        await expect(
          page.getByRole("status", { name: "A new version is available" })
        ).toBeVisible();
        expect(responses.some((row) => row.path === "/api/v1/dashboard/builds")).toBe(true);
        expect(responses.filter((row) => row.fromWorker)).toEqual([]);
        const reload = page.waitForEvent("load");
        await failBuildScript(page);
        await reload;
        await expect(page.getByRole("heading", { name: "Settings", exact: true })).toBeVisible();
        expect(responses.some((row) => row.path === nextEntry)).toBe(true);
        expect(responses.some((row) => row.path === settings)).toBe(true);
        expect(responses.filter((row) => row.fromWorker)).toEqual([]);
      } finally {
        await context.close();
      }
    }
  );
});
