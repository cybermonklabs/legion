import { expect, test } from "bun:test";

const source = await Bun.file(new URL("../../../public/sw.js", import.meta.url)).text();

interface Shown {
  readonly tag: string;
  readonly title: string;
  readonly body: string;
  readonly data: { readonly as_of?: string };
  closed: boolean;
  listed: boolean;
  close(): void;
}

interface Worker {
  push(payload: unknown): Promise<void>;
  /** Lists every notification the worker has shown, as a browser does once it has caught up. */
  list(): void;
  /** Dismisses the notification of `tag` as the person does, outside this worker's own code. */
  dismiss(tag: string): void;
  live(): string[];
}

/** Runs `web/public/sw.js` against a registration whose list of shown notifications can lag the
 *  `showNotification` that made each one, which is what lets one push read the state another push
 *  has already written. */
function worker(): Worker {
  const shown: Shown[] = [];
  const handlers = new Map<string, ((event: unknown) => void)[]>();
  const registration = {
    getNotifications: async (options?: { tag?: string }) =>
      shown.filter(
        (row) =>
          !row.closed && row.listed && (options?.tag === undefined || row.tag === options.tag)
      ),
    showNotification: async (
      title: string,
      options: { body: string; tag: string; data: { as_of?: string } }
    ) => {
      for (const old of shown) if (!old.closed && old.tag === options.tag) old.closed = true;
      shown.push({
        body: options.body,
        close() {
          this.closed = true;
        },
        closed: false,
        data: options.data,
        listed: false,
        tag: options.tag,
        title,
      });
    },
  };
  const scope = {
    addEventListener: (type: string, handler: (event: unknown) => void) => {
      handlers.set(type, [...(handlers.get(type) ?? []), handler]);
    },
    clients: { claim: async () => undefined, matchAll: async () => [], openWindow: async () => {} },
    importScripts: () => undefined,
    location: { origin: "https://dispatch.test" },
    registration,
    removeEventListener: () => undefined,
  };
  new Function("self", source)(scope);
  const fire = (type: string, event: unknown) => {
    for (const handler of handlers.get(type) ?? []) handler(event);
  };
  return {
    dismiss: (tag: string) => {
      for (const row of shown) {
        if (row.closed || row.tag !== tag) continue;
        row.closed = true;
        fire("notificationclose", { notification: row });
      }
    },
    list: () => {
      for (const row of shown) row.listed = true;
    },
    live: () =>
      shown
        .filter((row) => !row.closed)
        .map((row) => `${row.tag}@${row.data?.as_of}`)
        .sort(),
    push: async (payload: unknown) => {
      const waits: Promise<unknown>[] = [];
      fire("push", {
        data: { json: () => payload },
        waitUntil: (work: Promise<unknown>) => waits.push(work),
      });
      await Promise.all(waits);
    },
  };
}

const START = Date.UTC(2026, 0, 1);

const push = (id: string, waiting: string[], offset: number, body: string) => ({
  notification: {
    body,
    data: {
      as_of: new Date(START + offset).toISOString(),
      ask_id: id,
      complete: true,
      waiting,
    },
    navigate: "https://dispatch.test",
    tag: `ask-${id}`,
    title: "New release",
  },
});

const older = push("first", ["first"], 0, "First wait");
const middle = push("second", ["second"], 1_000, "Second ask starts after the first wait ends");
const latest = push("first", ["first", "second"], 2_000, "First ask waits again");

const KEPT = [
  `ask-first@${latest.notification.data.as_of}`,
  `ask-second@${middle.notification.data.as_of}`,
];

test("an older push for the same ask cannot replace the newer wait the worker has just shown", async () => {
  const sw = worker();
  await sw.push(latest);
  await sw.push(older);
  sw.list();
  await sw.push(middle);
  expect(sw.live()).toEqual(KEPT);
});

test("an older push for the same ask cannot replace the newer wait the list already holds", async () => {
  const sw = worker();
  await sw.push(latest);
  sw.list();
  await sw.push(older);
  sw.list();
  await sw.push(middle);
  expect(sw.live()).toEqual(KEPT);
});

test("a notification the person dismissed is forgotten, so the next push is the one shown", async () => {
  const sw = worker();
  await sw.push(latest);
  sw.list();
  sw.dismiss("ask-first");
  await sw.push(older);
  sw.list();
  expect(sw.live()).toEqual([`ask-first@${older.notification.data.as_of}`]);
});
