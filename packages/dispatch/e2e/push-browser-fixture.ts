import {
  type Browser,
  type BrowserContext,
  expect,
  type Page,
  type Worker,
} from "@playwright/test";
import { devSignInPath } from "./api";
import { keepTodaysConversation } from "./conversation-option";
import type { FakePush, FakePushSubscription } from "./fake-push";
import { keepTodaysIssuePage } from "./issue-page-option";
import type { PushRig } from "./push-rig";

const alice = "alice";
const settings = "/settings";
const question = "Can we ship the update?";
const ship = "Ship";
const title = "New release";

async function signIn(context: BrowserContext, origin: string) {
  const response = await context.request.get(new URL(devSignInPath(alice), origin).href, {
    maxRedirects: 0,
  });
  expect(response.status(), await response.text()).toBe(302);
  await keepTodaysConversation(context, alice);
  await keepTodaysIssuePage(context, alice);
}

async function waitForRegistration(page: Page): Promise<void> {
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

async function optInOnDevice(page: Page): Promise<void> {
  const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
  await expect(toggle).toBeEnabled();
  await expect(toggle).not.toBeChecked();
  await toggle.click();
  await expect(toggle).toBeChecked();
}

async function controlledPage(page: Page): Promise<void> {
  await waitForRegistration(page);
  if (!(await page.evaluate(() => navigator.serviceWorker.controller !== null))) {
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

async function deliverShown<Push extends { readonly notification: { readonly tag: string } }>(
  page: Page,
  worker: Worker,
  push: Push
): Promise<void> {
  const { tag } = push.notification;
  const key = `dispatchPushShown ${tag}`;
  await worker.evaluate(
    ({ key, tag }) => {
      const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
      const show = registration.showNotification;
      registration.showNotification = async (title, options) => {
        await show.call(registration, title, options);
        if (options?.tag !== tag) return;
        registration.showNotification = show;
        Reflect.set(self, key, true);
      };
    },
    { key, tag }
  );
  await deliver(page, push);
  await expect
    .poll(() => worker.evaluate((key) => Reflect.get(self, key), key), {
      message: `the worker shows ${tag}, which a read of the notifications before that would delete`,
    })
    .toBe(true);
  await worker.evaluate((key) => Reflect.deleteProperty(self, key), key);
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
          (entry) => entry.plaintext.notification.data.ask_id === askID
        );
        return sent?.plaintext.notification.data.ask_id;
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

async function deliverRaw(worker: Worker, payload: unknown): Promise<void> {
  await worker.evaluate(async (data) => {
    const { PushEvent } = self as unknown as {
      PushEvent: new (type: string, init: { data: string }) => Event;
    };
    const event = new PushEvent("push", { data });
    const waits: Promise<unknown>[] = [];
    Object.defineProperty(event, "waitUntil", {
      value: (work: Promise<unknown>) => waits.push(work),
    });
    self.dispatchEvent(event);
    if (waits.length !== 1) throw new Error("The worker did not handle the raw push");
    await Promise.all(waits);
  }, JSON.stringify(payload));
}

export {
  alice,
  answer,
  controlledPage,
  deliver,
  deliverRaw,
  deliverShown,
  newSubscription,
  notifications,
  optInOnDevice,
  pushFor,
  question,
  received,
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
  waitForRegistration,
};
