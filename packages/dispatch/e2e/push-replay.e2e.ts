/** @stack real Dispatch delivers asks and the worker applies each waiting snapshot. */
import { expect, type Page, type Worker } from "@playwright/test";
import { createAsk, createIssue, createProject } from "./api";
import {
  alice,
  deliver,
  deliverShown,
  deliverRaw,
  newSubscription,
  notifications,
  optInOnDevice,
  pushFor,
  question,
  received,
  registered,
  settings,
  ship,
  signInAt,
  stubSubscribe,
  tags,
  title,
} from "./push-browser-fixture";
import { pushTest } from "./push-rig";

pushTest.use({ channel: "chromium" });

pushTest.skip(Boolean(process.env.PLAYWRIGHT_BASE_URL), "this row starts its own keyed server");

pushTest("acceptance: two waiting asks delivered out of order", async ({ browser, rig }) => {
  const context = await signInAt(browser, rig.origin);
  try {
    const agent = { as: "agent", baseUrl: rig.origin } as const;
    await context.grantPermissions(["notifications"], { origin: rig.origin });
    await stubSubscribe(context, await newSubscription(rig.push));
    const page = await context.newPage();
    await page.goto(`${rig.origin}${settings}`);
    const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
    await expect(toggle).not.toBeChecked();
    await toggle.click();
    await expect(toggle).toBeChecked();
    const worker = await registered(page);
    await createProject({ key: "PUSH", name: "Push acceptance", default_assignee: alice }, agent);
    const issue = await createIssue({ project: "PUSH", title }, agent);
    const options = [{ label: ship }, { label: "Wait" }];
    const first = await createAsk(issue.key, { question, options }, agent);
    const older = (await pushFor(rig, first.id)).plaintext;
    const second = await createAsk(
      issue.key,
      { question: "Can we ship the second update?", options },
      agent
    );
    const newer = (await pushFor(rig, second.id)).plaintext;
    expect(
      (await received(rig.push)).map((entry) => entry.plaintext.notification.data.ask_id)
    ).toEqual([first.id, second.id]);

    await deliverRaw(worker, newer);
    expect(await tags(worker)).toEqual([`ask-${second.id}`]);
    await deliverRaw(worker, older);
    expect(await tags(worker)).toEqual([`ask-${first.id}`, `ask-${second.id}`].sort());
    expect(older.notification.data.as_of).toMatch(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/);
    expect(Date.parse(older.notification.data.as_of)).toBeLessThan(
      Date.parse(newer.notification.data.as_of)
    );
  } finally {
    await context.close();
  }
});

for (let turn = 0; turn < 10; turn += 1) {
pushTest(
  `an older push for the same ask cannot make a later wait disappear PROBE ${turn}`,
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      await optInOnDevice(page);
      const worker = await registered(page);
      await leaveAppForSyntheticPushes(page, rig.origin);
      const start = Date.now();
      const push = (id: string, waiting: string[], offset: number, body: string) => ({
        web_push: 8030,
        mutable: true,
        notification: {
          title,
          body,
          tag: `ask-${id}`,
          navigate: rig.origin,
          data: {
            ask_id: id,
            waiting,
            complete: true,
            as_of: new Date(start + offset).toISOString(),
          },
        },
      });
      const older = push("first", ["first"], 0, "First wait");
      const middle = push(
        "second",
        ["second"],
        1_000,
        "Second ask starts after the first wait ends"
      );
      const latest = push("first", ["first", "second"], 2_000, "First ask waits again");

      await deliverRacing(page, worker, latest, older);
      await worker.evaluate(() => {
        const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
        const show = registration.showNotification;
        registration.showNotification = async (title, options) => {
          await new Promise((resolve) => setTimeout(resolve, 300));
          return show.call(registration, title, options);
        };
      });
      await deliverShown(page, worker, middle);
      await expect.poll(() => tags(worker)).toEqual(["ask-first", "ask-second"]);
      expect((await notifications(worker)).find((row) => row.tag === "ask-first")).toMatchObject({
        body: latest.notification.body,
        data: { as_of: latest.notification.data.as_of },
      });
    } finally {
      await context.close();
    }
  }
);
}

interface PushRaceGate {
  readonly firstShow: Promise<void>;
  readonly readsAtSecondEvent: Promise<number>;
  release(): void;
}

async function deliverRacing(page: Page, worker: Worker, first: unknown, second: unknown) {
  const key = "dispatchPushRace";
  await worker.evaluate((key) => {
    const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
    const get = registration.getNotifications;
    const show = registration.showNotification;
    const firstShow = Promise.withResolvers<void>();
    const readsAtSecondEvent = Promise.withResolvers<number>();
    const unblock = Promise.withResolvers<void>();
    let reads = 0;
    let events = 0;
    registration.getNotifications = (options) => {
      reads++;
      return get.call(registration, options);
    };
    registration.showNotification = async (title, options) => {
      firstShow.resolve();
      await unblock.promise;
      return show.call(registration, title, options);
    };
    const observe = () => {
      if (++events === 2) readsAtSecondEvent.resolve(reads);
    };
    self.addEventListener("push", observe);
    const gate: PushRaceGate = {
      firstShow: firstShow.promise,
      readsAtSecondEvent: readsAtSecondEvent.promise,
      release() {
        self.removeEventListener("push", observe);
        registration.getNotifications = get;
        registration.showNotification = show;
        unblock.resolve();
      },
    };
    Reflect.set(self, key, gate);
  }, key);
  try {
    await deliver(page, first);
    await worker.evaluate((key) => (Reflect.get(self, key) as PushRaceGate).firstShow, key);
    await deliver(page, second);
    expect(
      await worker.evaluate(
        (key) => (Reflect.get(self, key) as PushRaceGate).readsAtSecondEvent,
        key
      )
    ).toBe(1);
  } finally {
    await worker.evaluate((key) => {
      (Reflect.get(self, key) as PushRaceGate).release();
      Reflect.deleteProperty(self, key);
    }, key);
  }
}

async function leaveAppForSyntheticPushes(page: Page, origin: string): Promise<void> {
  await page.goto(`${origin}/push-label.js`);
  await expect
    .poll(() => page.evaluate(() => navigator.serviceWorker.controller?.scriptURL))
    .toBe(`${origin}/sw.js`);
}

pushTest("a proposed notification uses the same keep and close rules", async ({ browser, rig }) => {
  const context = await signInAt(browser, rig.origin);
  try {
    await context.grantPermissions(["notifications"], { origin: rig.origin });
    await stubSubscribe(context, await newSubscription(rig.push));
    const page = await context.newPage();
    await page.goto(`${rig.origin}${settings}`);
    await optInOnDevice(page);
    const worker = await registered(page);
    await leaveAppForSyntheticPushes(page, rig.origin);
    const start = Date.now();
    const push = (id: string, waiting: string[], offset: number, body: string) => ({
      title,
      body,
      navigate: rig.origin,
      tag: `ask-${id}`,
      data: {
        ask_id: id,
        waiting,
        complete: true,
        as_of: new Date(start + offset).toISOString(),
      },
    });
    const old = push("first", ["first"], 0, "Earlier wait");
    const finished = push("finished", ["finished"], 1_000, "Later to be answered");
    const latest = push("first", ["first"], 2_000, "Current wait");

    expect(await deliverProposed(worker, finished)).toMatchObject([
      { body: finished.body, silent: false },
    ]);
    expect(await deliverProposed(worker, latest)).toMatchObject([
      { body: latest.body, silent: false },
    ]);
    await expect.poll(() => tags(worker)).toEqual([latest.tag]);
    expect(await deliverProposed(worker, old)).toEqual([{ body: latest.body, silent: true }]);
    await expect
      .poll(() => notifications(worker))
      .toMatchObject([
        { tag: latest.tag, body: latest.body, data: { ...latest.data, navigate: rig.origin } },
      ]);
  } finally {
    await context.close();
  }
});

pushTest("a new wait alerts again while a retry does not", async ({ browser, rig }) => {
  const context = await signInAt(browser, rig.origin);
  try {
    await context.grantPermissions(["notifications"], { origin: rig.origin });
    await stubSubscribe(context, await newSubscription(rig.push));
    const page = await context.newPage();
    await page.goto(`${rig.origin}${settings}`);
    await optInOnDevice(page);
    const worker = await registered(page);
    await leaveAppForSyntheticPushes(page, rig.origin);
    const found = new Date().toISOString();
    const later = new Date(Date.parse(found) + 1_000).toISOString();
    const data = {
      ask_id: "repeat",
      waiting: ["repeat"],
      complete: true,
      as_of: found,
      found_at: found,
    };
    const notice = { title, body: question, navigate: rig.origin, tag: "ask-repeat", data };
    await deliverProposed(worker, notice);
    const next = { ...notice, data: { ...data, as_of: later, found_at: later } };
    expect(await deliverProposed(worker, next)).toMatchObject([{ renotify: true }]);
    expect(await deliverProposed(worker, next)).toMatchObject([{ renotify: false }]);
  } finally {
    await context.close();
  }
});

function deliverProposed(
  worker: Worker,
  notification: { title: string; body: string; navigate: string; tag: string; data: object }
): Promise<{ body?: string; silent?: boolean | null; renotify?: boolean }[]> {
  return worker.evaluate(async ({ title, body, navigate, tag, data }) => {
    const { registration, PushEvent } = self as unknown as {
      registration: ServiceWorkerRegistration;
      PushEvent: new (
        type: string,
        init: { data: null; notification: Notification }
      ) => Event & {
        readonly data: unknown;
      };
    };
    const show = registration.showNotification.bind(registration);
    const stagingTag = "fixture-proposed";
    await show(title, { body, data, tag: stagingTag, silent: false });
    const [proposal] = await registration.getNotifications({ tag: stagingTag });
    if (!proposal) throw new Error("The fixture did not create the proposed notification");
    proposal.close();
    Object.defineProperties(proposal, { tag: { value: tag }, navigate: { value: navigate } });
    const event = new PushEvent("push", { data: null, notification: proposal });
    if (Reflect.get(event, "notification") !== proposal) {
      Object.defineProperty(event, "notification", { value: proposal });
    }
    if (event.data !== null) Object.defineProperty(event, "data", { value: null });

    const waits: Promise<unknown>[] = [];
    Object.defineProperty(event, "waitUntil", {
      value: (work: Promise<unknown>) => waits.push(work),
    });
    const shown: { body?: string; silent?: boolean | null; renotify?: boolean }[] = [];
    const original = registration.showNotification;
    registration.showNotification = (heading, options) => {
      const renotify = options && Reflect.get(options, "renotify");
      shown.push({
        body: options?.body,
        silent: options?.silent,
        ...(typeof renotify === "boolean" ? { renotify } : {}),
      });
      return show(heading, options);
    };
    try {
      self.dispatchEvent(event);
      await Promise.all(waits);
      return shown;
    } finally {
      registration.showNotification = original;
    }
  }, notification);
}
