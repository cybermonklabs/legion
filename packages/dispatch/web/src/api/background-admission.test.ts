import { expect, jest, test } from "bun:test";
import { type Sleep, sleep } from "@legion/contracts/dispatch-api-constants";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { IDBFactory } from "fake-indexeddb";

import { quietConsoleError } from "../__tests__/act-warnings";
import { onFakeClock } from "../__tests__/fake-clock";
import { restorePageVisibility, setPageHidden } from "../__tests__/page-visibility";
import {
  ADMISSION_CAPACITY,
  ADMISSION_DATABASE,
  ADMISSION_KEY,
  ADMISSION_REFILL_MS,
  ADMISSION_STORE,
  type Admission,
  type AdmissionOrigin,
  type AdmissionRecord,
  BackgroundAdmission,
  backgroundAdmission,
  decideAdmission,
} from "./background-admission";

// The browser's one budget of background starts (`background-admission.ts`), driven here as a
// browser runs it: each tab is a coordinator of its own, every tab of one browser shares one
// IndexedDB factory (`fake-indexeddb`: a fresh one for each row, but the global one for the row of
// the page's own admission, so no row reads another's record) and, where the browser has them,
// one lock manager (`browserLocks` below). Every row of a coordinator runs on Bun's fake clock:
// the timed wait each claim makes is the page's own (`sleep`), so the clock a row moves is the
// only time that passes, and a start's time is the fake clock's, to the millisecond. IndexedDB
// still answers on real turns of the event loop (`fake-indexeddb` runs its work on the real
// `setImmediate`, which the fake clock leaves alone), so a row lets every claim go as far as it
// goes on real turns before it moves the clock (`settle`).

/** The most background starts the bucket permits in any rolling minute on a steady clock: four at
 *  once, then one each 570 ms. */
const CEILING = Math.floor(ADMISSION_CAPACITY + 60_000 / ADMISSION_REFILL_MS);

/** One request for one start, as a row asked for it. */
interface Asked {
  readonly origin: AdmissionOrigin;
  /** When it was asked for, on the fake clock. */
  readonly askedAt: number;
  /** Calls the request off, as its caller's signal does. */
  readonly controller: AbortController;
  /** When it was admitted, on the fake clock; `undefined` until it is. */
  startedAt: number | undefined;
  /** What it was admitted with, for a row that hands it to transport itself. */
  admission: Admission | undefined;
  /** What its admission rejected with; `undefined` unless it did. */
  error: unknown;
}

/** One request for the lock, as the browser keeps it: the tab that made it, and its grant. */
interface LockRequest {
  readonly tab: number;
  readonly name: string;
  readonly grant: () => void;
}

/** What one tab sees of its browser's Web Locks, and what a row reads of them. */
interface TabLocks {
  /** The tab's `navigator.locks`. */
  readonly locks: LockManager;
  /** This tab's requests the browser has not granted yet. */
  pending(): number;
  /** The locks this tab holds now. */
  held(): number;
  /** The most requests, waiting and held together, this tab ever had out at once. */
  most(): number;
  /** The tab closes: the browser drops its waiting requests, takes back the lock it holds, and
   *  grants it nothing again. */
  close(): void;
}

/**
 * A browser's Web Locks, as `navigator.locks` grants an exclusive lock: one holder per name, and
 * every other request for it queued in the order it was made and granted first-come as the holder
 * lets go, which it does when the promise its callback returned settles. A request whose `signal`
 * aborts before it is granted leaves the queue and rejects with the signal's reason; one aborted
 * after its grant changes nothing. A tab that closes has its waiting requests dropped and its held
 * lock released, as the browser does when a tab goes.
 *
 * How faithful it is: those are the rules of the Web Locks standard this module rests on, but it
 * grants in a microtask where a browser grants in a task of its own, and it carries only what the
 * module uses - exclusive mode and `request(name, { signal }, callback)` - and none of `shared`,
 * `ifAvailable`, `steal` or `query`. The browser rows of `e2e/background-read-budget.e2e.ts` run
 * on the real one.
 */
function browserLocks(): { open(): TabLocks } {
  const queues = new Map<string, LockRequest[]>();
  const holders = new Map<string, LockRequest>();
  const grantNext = (name: string) => {
    if (holders.has(name)) return;
    const next = queues.get(name)?.shift();
    if (next === undefined) return;
    holders.set(name, next);
    next.grant();
  };
  const release = (request: LockRequest) => {
    if (holders.get(request.name) !== request) return;
    holders.delete(request.name);
    grantNext(request.name);
  };
  let tabs = 0;
  return {
    open(): TabLocks {
      tabs += 1;
      const tab = tabs;
      let closed = false;
      let most = 0;
      const pending = () =>
        [...queues.values()].flat().filter((request) => request.tab === tab).length;
      const held = () => [...holders.values()].filter((request) => request.tab === tab).length;
      const request = (
        name: string,
        options: LockOptions,
        callback: (lock: Lock | null) => unknown
      ): Promise<unknown> => {
        const { promise, resolve, reject } = Promise.withResolvers<unknown>();
        // A closed tab's page runs nothing again.
        if (closed) return promise;
        const signal = options.signal;
        if (signal?.aborted === true) {
          reject(signal.reason);
          return promise;
        }
        const withdraw = () => {
          const queue = queues.get(name) ?? [];
          const at = queue.indexOf(entry);
          if (at === -1) return;
          queue.splice(at, 1);
          reject(signal?.reason);
        };
        const entry: LockRequest = {
          grant: () => {
            signal?.removeEventListener("abort", withdraw);
            void Promise.resolve()
              .then(() => callback({ mode: "exclusive", name } as Lock))
              .then(
                (value) => {
                  release(entry);
                  resolve(value);
                },
                (error: unknown) => {
                  release(entry);
                  reject(error);
                }
              );
          },
          name,
          tab,
        };
        signal?.addEventListener("abort", withdraw, { once: true });
        queues.set(name, [...(queues.get(name) ?? []), entry]);
        most = Math.max(most, pending() + held());
        grantNext(name);
        return promise;
      };
      return {
        close() {
          closed = true;
          for (const [name, queue] of queues) {
            queues.set(
              name,
              queue.filter((waiting) => waiting.tab !== tab)
            );
          }
          for (const holder of [...holders.values()]) {
            if (holder.tab === tab) release(holder);
          }
        },
        held,
        locks: { request } as unknown as LockManager,
        most: () => most,
        pending,
      };
    },
  };
}

/** What one tab's page sees of its browser's IndexedDB - the factory every tab shares - with the
 *  open requests and transactions its page has out counted: so a row can tell when every claim has
 *  gone as far as it goes without the clock moving (`busy`), and how many transactions the tab
 *  ever had out at once. */
interface TabStorage {
  readonly factory: IDBFactory;
  /** The open requests and transactions of this tab not yet finished. */
  busy(): number;
  /** The most transactions this tab ever had out at once. */
  mostTransactions(): number;
  /** Called as this tab writes the record, inside the transaction, before it commits. */
  onPut: (() => void) | undefined;
}

function tabStorage(shared: IDBFactory): TabStorage {
  let busy = 0;
  let transactions = 0;
  let most = 0;
  const out = (target: EventTarget, ends: readonly string[], transaction: boolean) => {
    busy += 1;
    if (transaction) {
      transactions += 1;
      most = Math.max(most, transactions);
    }
    const done = () => {
      busy -= 1;
      if (transaction) transactions -= 1;
      for (const end of ends) target.removeEventListener(end, done);
    };
    for (const end of ends) target.addEventListener(end, done);
  };
  const storage: TabStorage = {
    busy: () => busy,
    factory: {
      open(name: string, version?: number) {
        const request = shared.open(name, version);
        out(request, ["success", "error"], false);
        request.addEventListener("success", () => {
          const database = request.result;
          const transaction = database.transaction.bind(database);
          database.transaction = ((...args: Parameters<IDBDatabase["transaction"]>) => {
            const made = transaction(...args);
            out(made, ["complete", "abort"], true);
            const objectStore = made.objectStore.bind(made);
            made.objectStore = (store: string) => {
              const opened = objectStore(store);
              const put = opened.put.bind(opened);
              opened.put = (...values: Parameters<IDBObjectStore["put"]>) => {
                const written = put(...values);
                storage.onPut?.();
                return written;
              };
              return opened;
            };
            return made;
          }) as IDBDatabase["transaction"];
        });
        return request;
      },
    } as IDBFactory,
    mostTransactions: () => most,
    onPut: undefined,
  };
  return storage;
}

/** One tab of a browser: its coordinator, what it sees of the browser's storage and locks, and
 *  the requests a row asked of it. */
interface Tab {
  readonly admission: BackgroundAdmission;
  readonly storage: TabStorage;
  /** The tab's locks; `undefined` in a browser without them. */
  readonly locks: TabLocks | undefined;
  readonly asked: Asked[];
  /** Shows the tab's page, or hides it. */
  show(shown: boolean): void;
  /** Asks for one start of `origin`. The start is handed to transport the moment it is admitted
   *  (`Admission.started`), unless `hand` is false and the row hands it over itself. `targeted`
   *  makes the request a targeted one once it aborts (`AdmissionRequest.targeted`). */
  ask(
    origin: AdmissionOrigin,
    options?: { readonly hand?: boolean; readonly targeted?: AbortSignal }
  ): Asked;
  /** The tab closes: its locks go back to the browser, and its page runs no timer again. */
  close(): void;
}

/** A browser: its tabs, the factory and the locks they share, every start any of its tabs made in
 *  the order made, and the time each timed wait its tabs have out ends. */
interface Browser {
  readonly shared: IDBFactory;
  readonly locks: { open(): TabLocks } | undefined;
  readonly tabs: Tab[];
  readonly starts: { readonly at: number; readonly asked: Asked; readonly tab: Tab }[];
  readonly deadlines: Set<{ readonly at: number }>;
}

/** A browser with Web Locks, as a secure origin has, or without them, as a plain-HTTP one has. */
function browser(locks = true): Browser {
  return {
    deadlines: new Set(),
    locks: locks ? browserLocks() : undefined,
    shared: new IDBFactory(),
    starts: [],
    tabs: [],
  };
}

/** Opens a tab of `browser`, shown unless `shown` is false. */
function openTab(browser: Browser, { shown = true }: { readonly shown?: boolean } = {}): Tab {
  let visible = shown;
  const listeners = new Set<(focused: boolean) => void>();
  const gone = new AbortController();
  const storage = tabStorage(browser.shared);
  const locks = browser.locks?.open();
  // The page's own timed wait, on the fake clock, with the time it ends kept for the row's clock
  // (`runTo`). A closed tab's page runs nothing again: its wait neither ends nor fails.
  const wait: Sleep = (ms, signal) => {
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    const deadline = { at: Date.now() + ms };
    browser.deadlines.add(deadline);
    const ended = signal == null ? gone.signal : AbortSignal.any([signal, gone.signal]);
    sleep(ms, ended).then(
      () => {
        browser.deadlines.delete(deadline);
        resolve();
      },
      (error: unknown) => {
        browser.deadlines.delete(deadline);
        if (!gone.signal.aborted) reject(error);
      }
    );
    return promise;
  };
  const admission = new BackgroundAdmission({
    indexedDB: storage.factory,
    locks: locks?.locks,
    now: () => Date.now(),
    visibility: {
      isFocused: () => visible,
      subscribe(listener) {
        listeners.add(listener);
        return () => {
          listeners.delete(listener);
        };
      },
    },
    wait,
  });
  const tab: Tab = {
    admission,
    ask(origin, { hand = true, targeted } = {}) {
      const controller = new AbortController();
      const asked: Asked = {
        admission: undefined,
        askedAt: Date.now(),
        controller,
        error: undefined,
        origin,
        startedAt: undefined,
      };
      tab.asked.push(asked);
      void admission.admit({ origin, signal: controller.signal, targeted }).then(
        (granted) => {
          asked.startedAt = Date.now();
          asked.admission = granted;
          browser.starts.push({ asked, at: asked.startedAt, tab });
          if (hand) granted.started();
        },
        (error: unknown) => {
          asked.error = error;
        }
      );
      return asked;
    },
    asked: [],
    close() {
      gone.abort();
      locks?.close();
    },
    locks,
    show(next) {
      visible = next;
      for (const listener of [...listeners]) listener(next);
    },
    storage,
  };
  browser.tabs.push(tab);
  return tab;
}

/** Lets every claim of `browser` go as far as it goes without the clock moving: real turns of the
 *  event loop until no tab has an IndexedDB request or transaction out, so each claim is in its
 *  timed wait, waiting for the lock, or over. */
async function settle(browser: Browser): Promise<void> {
  await turn();
  await turnsUntil(
    "every claim gone as far as it goes without the clock",
    () => browser.tabs.every((tab) => tab.storage.busy() === 0),
    { state: () => `busy: ${browser.tabs.map((tab) => tab.storage.busy()).join(", ")}` }
  );
}

/** The time the first timed wait the tabs of `browser` have out ends, if one is out. */
function nextDeadline(browser: Browser): number | undefined {
  let next: number | undefined;
  for (const deadline of browser.deadlines) {
    if (next === undefined || deadline.at < next) next = deadline.at;
  }
  return next;
}

/** Moves the fake clock to the end of the next timed wait, firing every wait that ends then in
 *  one move, as a browser fires the timers of several tabs that end in the same instant. */
function advanceToNextWait(browser: Browser): boolean {
  const next = nextDeadline(browser);
  if (next === undefined) return false;
  // Bun runs a wait of 0 ms 1 ms on, and a move of 0 ms moves the clock 1 ms.
  if (next > Date.now()) jest.advanceTimersByTime(next - Date.now());
  else jest.advanceTimersToNextTimer();
  return true;
}

/** Runs `browser` until `done` holds, moving the clock from one wait's end to the next. */
async function runUntil(browser: Browser, done: () => boolean, what: string): Promise<void> {
  for (;;) {
    await settle(browser);
    if (done()) return;
    if (!advanceToNextWait(browser)) {
      throw new Error(`nothing is left to wait for, and still not ${what}`);
    }
  }
}

/** Runs `browser` until the fake clock reads `end`: every wait that ends by then ends, in order,
 *  and the clock then moves on to `end`. */
async function runTo(browser: Browser, end: number): Promise<void> {
  for (;;) {
    await settle(browser);
    const next = nextDeadline(browser);
    if (next === undefined || next > end) break;
    advanceToNextWait(browser);
  }
  if (end > Date.now()) jest.advanceTimersByTime(end - Date.now());
  await settle(browser);
}

/** The fake clock's pending timers, after the one happy-dom arms at zero delay each time the last
 *  of the page's timers ends - its own bookkeeping (`AsyncTaskManager.resolveWhenComplete`), which
 *  runs nothing of the page's - has run: it is run first, moving the clock 1 ms, within which no
 *  wait of the admission's ends. */
function timersOut(): number {
  jest.advanceTimersByTime(1);
  return jest.getTimerCount();
}

/** Calls off every request of `browser` still waiting, and lets the claims end. */
async function closeBrowser(browser: Browser): Promise<void> {
  for (const tab of browser.tabs) {
    for (const asked of tab.asked) {
      if (asked.startedAt === undefined) asked.controller.abort();
    }
  }
  await settle(browser);
}

/** The most starts in any half-open minute `[t, t + 60 000 ms)`, wherever it falls - one that
 *  crosses a wall-clock minute among them. The busiest window can always be slid forward until it
 *  opens on a start without losing one, so the window that opens at each start finds it. */
function busiestMinute(starts: readonly number[]): number {
  const sorted = [...starts].sort((a, b) => a - b);
  let most = 0;
  let end = 0;
  for (let first = 0; first < sorted.length; first += 1) {
    while (end < sorted.length && sorted[end] < sorted[first] + 60_000) end += 1;
    most = Math.max(most, end - first);
  }
  return most;
}

/** The fake clock's start times of every start `browser` made. */
function startTimes(browser: Browser, tab?: Tab): number[] {
  return browser.starts.filter((start) => tab === undefined || start.tab === tab).map((s) => s.at);
}

function settled<T>(request: IDBRequest<T>): Promise<T> {
  const { promise, resolve, reject } = Promise.withResolvers<T>();
  request.onsuccess = () => resolve(request.result);
  request.onerror = () => reject(request.error);
  return promise;
}

/** Reads or writes the browser's record directly, as another tab's page would, through a
 *  connection of its own that it closes after. */
async function onRecord(
  factory: IDBFactory,
  change: (store: IDBObjectStore) => IDBRequest
): Promise<unknown> {
  const database = await settled(factory.open(ADMISSION_DATABASE));
  try {
    const transaction = database.transaction(ADMISSION_STORE, "readwrite");
    const request = change(transaction.objectStore(ADMISSION_STORE));
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    transaction.oncomplete = () => resolve();
    transaction.onabort = () => reject(transaction.error);
    await promise;
    return request.result;
  } finally {
    database.close();
  }
}

function readRecord(factory: IDBFactory): Promise<unknown> {
  return onRecord(factory, (store) => store.get(ADMISSION_KEY));
}

// The decision alone, over the record and the time: a bucket of four, refilled one token each
// 570 ms, which grants a start only for a token it holds, never against one to come, so on a
// steady clock it permits floor(4 + 60 000 / 570) = 109 starts in any rolling minute. A stored
// time later than now - a clock stepped backwards since it was written, here or in another tab -
// is read as now, and the record written says now: the next token is 570 ms away at most, not as
// far away as the clock stepped.
test("the decision refills one token each 570 ms up to four, takes one or names when the next is ready, and clamps a stored time later than now", () => {
  expect(CEILING).toBe(109);
  // No record yet: a full bucket, one token taken.
  expect(decideAdmission(undefined, 10_000)).toEqual({
    granted: true,
    record: { tokens: 3, updatedAt: 10_000 },
  });
  // Empty: no start until a whole token has refilled, 570 ms on.
  expect(decideAdmission({ tokens: 0, updatedAt: 10_000 }, 10_000)).toEqual({
    granted: false,
    readyAt: 10_570,
    record: { tokens: 0, updatedAt: 10_000 },
  });
  expect(decideAdmission({ tokens: 0, updatedAt: 10_000 }, 10_569)).toMatchObject({
    granted: false,
    readyAt: 10_570,
  });
  expect(decideAdmission({ tokens: 0, updatedAt: 10_000 }, 10_570)).toEqual({
    granted: true,
    record: { tokens: 0, updatedAt: 10_570 },
  });
  // Half a token is ready after half the wait.
  expect(decideAdmission({ tokens: 0.5, updatedAt: 10_000 }, 10_000)).toMatchObject({
    granted: false,
    readyAt: 10_285,
  });
  // A long idle refills to four and no further.
  expect(decideAdmission({ tokens: 1, updatedAt: 0 }, 3_600_000)).toEqual({
    granted: true,
    record: { tokens: 3, updatedAt: 3_600_000 },
  });
  // Tokens are never read below zero, whatever is stored.
  expect(decideAdmission({ tokens: -5, updatedAt: 10_000 }, 10_000)).toMatchObject({
    granted: false,
    readyAt: 10_570,
  });
  // A stored time an hour later than now: read as now.
  expect(decideAdmission({ tokens: 0, updatedAt: 3_610_000 }, 10_000)).toEqual({
    granted: false,
    readyAt: 10_570,
    record: { tokens: 0, updatedAt: 10_000 },
  });
  expect(decideAdmission({ tokens: 2, updatedAt: 3_610_000 }, 10_000)).toEqual({
    granted: true,
    record: { tokens: 1, updatedAt: 10_000 },
  });
});

// A tab idle long enough to hold four tokens starts four at once, and then one each 570 ms.
test("four idle requests start at once, the fifth 570 ms later, and seven within 1,710 ms", async () => {
  await onFakeClock(async () => {
    const shared = browser();
    const tab = openTab(shared);
    const t0 = Date.now();
    for (let n = 0; n < 7; n += 1) tab.ask("recovery");
    await runUntil(shared, () => shared.starts.length === 7, "seven started");
    expect(startTimes(shared).map((at) => at - t0)).toEqual([0, 0, 0, 0, 570, 1_140, 1_710]);
  });
});

// The rolling minute the server counts: 121 distinct requests waiting at once, each started once,
// and at most 109 starts in any half-open window of 60 000 ms - the busiest of every window, read
// off the recorded starts, so a window that crosses a wall-clock minute counts as one that does
// not (the run begins 45.25 s into a minute, so its busiest window, which opens at the first
// start, spans two wall-clock minutes). It is exactly 109: the bucket does not run slower than its
// rate either.
test("121 waiting requests start at most 109 times in any rolling minute, minute boundaries included", async () => {
  await onFakeClock(async () => {
    jest.setSystemTime(new Date("2026-12-05T10:00:45.250Z"));
    const shared = browser();
    const tab = openTab(shared);
    for (let n = 0; n < 121; n += 1) tab.ask("recovery");
    await runUntil(shared, () => shared.starts.length === 121, "all 121 started");
    expect(new Set(shared.starts.map((start) => start.asked)).size).toBe(121);
    expect(busiestMinute(startTimes(shared))).toBe(CEILING);
  });
});

// The budget is the browser's, not the tab's: two tabs, each with enough waiting to reach the
// ceiling alone, start at most 109 together in any rolling minute, and each gets its share. A
// bucket held per tab - each tab its own record - lets each start its own 109, and fails here.
test("two tabs over one record start at most 109 in any rolling minute together, and both progress", async () => {
  await onFakeClock(async () => {
    const shared = browser();
    const first = openTab(shared);
    const second = openTab(shared);
    for (let n = 0; n < 121; n += 1) {
      first.ask("recovery");
      second.ask("recovery");
    }
    await runUntil(shared, () => shared.starts.length === 242, "all 242 started");
    expect(busiestMinute(startTimes(shared))).toBeLessThanOrEqual(CEILING);
    const t0 = shared.starts[0]?.at ?? 0;
    for (const tab of [first, second]) {
      expect(startTimes(shared, tab).filter((at) => at < t0 + 60_000).length).toBeGreaterThan(40);
    }
  });
});

// Ten tabs of one browser, the same bound together.
test("ten tabs over one record start at most 109 in any rolling minute together", async () => {
  await onFakeClock(async () => {
    const shared = browser();
    const tabs = Array.from({ length: 10 }, () => openTab(shared));
    for (let n = 0; n < 13; n += 1) {
      for (const tab of tabs) tab.ask("recovery");
    }
    await runUntil(shared, () => shared.starts.length === 130, "all 130 started");
    expect(busiestMinute(startTimes(shared))).toBeLessThanOrEqual(CEILING);
    for (const tab of tabs) expect(startTimes(shared, tab)).toHaveLength(13);
  });
});

// A clock stepped backwards: the record was last written by a page whose clock read an hour later
// than this one does now. The stored time is read as now, so the next start waits at most the
// 570 ms of one token; read as written, it would wait the hour.
test("a stored update time later than now is clamped, so the next start waits at most 570 ms", async () => {
  await onFakeClock(async () => {
    const shared = browser();
    const tab = openTab(shared);
    for (let n = 0; n < 4; n += 1) tab.ask("recovery");
    await runUntil(shared, () => shared.starts.length === 4, "the four started");
    const t0 = Date.now();
    const later: AdmissionRecord = { tokens: 0, updatedAt: t0 + 3_600_000 };
    await onRecord(shared.shared, (store) => store.put(later, ADMISSION_KEY));
    const next = tab.ask("recovery");
    await runUntil(shared, () => next.startedAt !== undefined, "the next started");
    expect((next.startedAt ?? Number.NaN) - t0).toBeLessThanOrEqual(ADMISSION_REFILL_MS);
  });
});

// First-come order across tabs, where the browser has Web Locks: one tab with 200 recovery reads
// waiting, and another tab that then needs one targeted correction. Each tab claims once at a
// time, and a claim that started its request asks for the lock again behind every tab already
// waiting, so the correction starts within (waiting tabs + 1) x 570 ms of being asked for: here,
// one tab waiting.
test("with Web Locks a correction in another tab starts within (waiting tabs + 1) x 570 ms behind a 200-request backlog", async () => {
  await onFakeClock(async () => {
    const shared = browser();
    const backlog = openTab(shared);
    const other = openTab(shared);
    const t0 = Date.now();
    for (let n = 0; n < 200; n += 1) backlog.ask("recovery");
    await runTo(shared, t0 + 2_000);
    const correction = other.ask("targeted");
    await runUntil(shared, () => correction.startedAt !== undefined, "the correction started");
    const waitingTabs = 1;
    expect((correction.startedAt ?? Number.NaN) - correction.askedAt).toBeLessThanOrEqual(
      (waitingTabs + 1) * ADMISSION_REFILL_MS
    );
    expect(backlog.asked.filter((asked) => asked.startedAt === undefined).length).toBeGreaterThan(
      180
    );
    await closeBrowser(shared);
  });
});

// One claimant per tab, in both paths: a tab with 200 requests waiting has at most one claim out
// at a time - one lock request, waiting or held, and one IndexedDB transaction - and a targeted
// request asked for after them is the next to start.
test("a tab with 200 waiting requests holds at most one claim, and a targeted request asked after them starts first", async () => {
  for (const withLocks of [true, false]) {
    await onFakeClock(async () => {
      const shared = browser(withLocks);
      const tab = openTab(shared);
      for (let n = 0; n < 200; n += 1) tab.ask("recovery");
      await runUntil(shared, () => shared.starts.length >= 10, "ten started");
      const correction = tab.ask("targeted");
      const next = shared.starts.length;
      await runUntil(shared, () => correction.startedAt !== undefined, "the correction started");
      // The start right after it was asked for is the correction's: the only targeted request.
      expect(shared.starts[next]?.asked.origin).toBe("targeted");
      if (tab.locks !== undefined) expect(tab.locks.most()).toBe(1);
      expect(tab.storage.mostTransactions()).toBe(1);
      await closeBrowser(shared);
    });
  }
});

// A recovery request whose read a targeted refresh reaches while it waits
// (`AdmissionRequest.targeted`) is picked as a targeted one from then on: in both paths it is the
// next to start, ahead of every recovery request asked before it.
test("a waiting recovery request made targeted starts before the recovery requests asked before it", async () => {
  for (const withLocks of [true, false]) {
    await onFakeClock(async () => {
      const shared = browser(withLocks);
      const tab = openTab(shared);
      for (let n = 0; n < ADMISSION_CAPACITY; n += 1) tab.ask("recovery");
      await runUntil(shared, () => shared.starts.length === ADMISSION_CAPACITY, "the bucket spent");
      const targeting = new AbortController();
      const backlog = Array.from({ length: 5 }, (_, n) =>
        tab.ask("recovery", n === 3 ? { targeted: targeting.signal } : {})
      );
      await settle(shared);
      targeting.abort();
      await runUntil(
        shared,
        () => shared.starts.length === ADMISSION_CAPACITY + 1,
        "the next request started"
      );
      // Which of the backlog started: the fourth asked, the one made targeted.
      const newestStart = shared.starts.at(-1);
      if (newestStart === undefined) throw new Error("expected the next request's start");
      expect(backlog.indexOf(newestStart.asked)).toBe(3);
      await closeBrowser(shared);
    });
  }
});

// The lock covers the token wait, the record's update and the request's start, and never its
// response: admitted, the request still holds it until it is handed to transport
// (`Admission.started`), and from that moment it is free while the response is still out - the
// next tab's claim has it at once. Through a wait for a token the claim holds it too, so the
// other tab's request waits its turn behind the one that waits for that token.
test("the lock is held through the token wait and the start, and free as soon as the start is handed to transport", async () => {
  await onFakeClock(async () => {
    const shared = browser();
    const tab = openTab(shared);
    const other = openTab(shared);

    // Admitted at once from a full bucket, and not yet handed over: the lock is still this tab's,
    // and the other tab's claim waits for it.
    const held = tab.ask("recovery", { hand: false });
    await settle(shared);
    const t0 = held.startedAt ?? Number.NaN;
    expect(tab.locks?.held()).toBe(1);
    const next = other.ask("recovery");
    await settle(shared);
    expect(other.locks?.pending()).toBe(1);
    expect(next.startedAt).toBeUndefined();

    // Handed to transport. Its response has not come, and never needs to for the lock to go: the
    // other tab's claim has it at once and starts its request, with the clock where it was.
    held.admission?.started();
    await settle(shared);
    expect(tab.locks?.held()).toBe(0);
    expect(next.startedAt).toBe(t0);

    // Two tokens are left: two requests start, and the third holds the lock through its wait for
    // the next token, so the other tab's request starts one token after it.
    const three = Array.from({ length: 3 }, () => tab.ask("recovery"));
    await settle(shared);
    expect(three.map((asked) => asked.startedAt)).toEqual([t0, t0, undefined]);
    expect(tab.locks?.held()).toBe(1);
    const after = other.ask("recovery");
    await settle(shared);
    expect(other.locks?.pending()).toBe(1);
    await runUntil(shared, () => after.startedAt !== undefined, "the other tab's request started");
    expect([three[2]?.startedAt, after.startedAt]).toEqual([
      t0 + ADMISSION_REFILL_MS,
      t0 + 2 * ADMISSION_REFILL_MS,
    ]);
  });
});

// A plain-HTTP origin has no `navigator.locks`: each claim is the record's transaction alone,
// retried at the time the next token is ready. Two tabs over one record still share the budget,
// the transactions serialize every claim, and both tabs make progress. No lock is no storage
// error: neither tab says its storage refused.
test("without Web Locks two tabs share the one record, serialize their claims and both make progress", async () => {
  await onFakeClock(async () => {
    const shared = browser(false);
    const first = openTab(shared);
    const second = openTab(shared);
    const refused: string[] = [];
    first.admission.onStorageRefused(() => refused.push("first"));
    second.admission.onStorageRefused(() => refused.push("second"));
    for (let n = 0; n < 121; n += 1) {
      first.ask("recovery");
      second.ask("recovery");
    }
    await runUntil(shared, () => shared.starts.length === 242, "all 242 started");
    expect(busiestMinute(startTimes(shared))).toBeLessThanOrEqual(CEILING);
    const t0 = shared.starts[0]?.at ?? 0;
    for (const tab of [first, second]) {
      expect(startTimes(shared, tab).filter((at) => at < t0 + 60_000).length).toBeGreaterThan(40);
      expect(tab.storage.mostTransactions()).toBe(1);
    }
    expect(refused).toEqual([]);
  });
});

// A request called off while it waits - its query removed, a promotion, a sign-out - rejects with
// the reason it was called off with, at once, and takes nothing with it: no token, no claim, no
// timer. Called off during the token wait, the wait's timer goes; called off as its claim writes
// the record, the transaction is rolled back; called off before it was asked, nothing is claimed.
test("an aborted wait rejects with its reason, takes no token, leaves no claim and no timer", async () => {
  await onFakeClock(async () => {
    const shared = browser();
    const tab = openTab(shared);
    for (let n = 0; n < 4; n += 1) tab.ask("recovery");
    await runUntil(shared, () => shared.starts.length === 4, "the four started");
    const t0 = Date.now();

    // During the token wait.
    const waiting = tab.ask("recovery");
    await settle(shared);
    expect(timersOut()).toBe(1);
    expect(tab.locks?.held()).toBe(1);
    jest.advanceTimersByTime(100);
    const removed = new Error("the query was removed");
    waiting.controller.abort(removed);
    await settle(shared);
    expect(waiting.error).toBe(removed);
    expect(waiting.startedAt).toBeUndefined();
    expect(timersOut()).toBe(0);
    expect((tab.locks?.pending() ?? 0) + (tab.locks?.held() ?? 0)).toBe(0);
    expect(await readRecord(shared.shared)).toEqual({ tokens: 0, updatedAt: t0 });
    // The token it waited for is still there: asked for when it is ready, a request starts then.
    await runTo(shared, t0 + ADMISSION_REFILL_MS);
    const after = tab.ask("recovery");
    await settle(shared);
    expect(after.startedAt).toBe(t0 + ADMISSION_REFILL_MS);

    // As its claim writes the record: four tokens have refilled, and the claim's transaction has
    // taken one when the request is called off. The write is rolled back, and the next four
    // requests find all four tokens.
    await runTo(shared, t0 + 5 * ADMISSION_REFILL_MS);
    const before = await readRecord(shared.shared);
    const signedOut = new Error("signed out");
    const writing = tab.ask("recovery");
    tab.storage.onPut = () => {
      tab.storage.onPut = undefined;
      writing.controller.abort(signedOut);
    };
    await settle(shared);
    expect(writing.error).toBe(signedOut);
    expect(await readRecord(shared.shared)).toEqual(before);
    const four = Array.from({ length: 4 }, () => tab.ask("recovery"));
    await settle(shared);
    expect(four.map((asked) => asked.startedAt)).toEqual(Array(4).fill(Date.now()));

    // Already called off when asked for.
    const gone = new Error("gone before it was asked");
    await expect(
      tab.admission.admit({ origin: "recovery", signal: AbortSignal.abort(gone) })
    ).rejects.toBe(gone);
    await settle(shared);
    expect(timersOut()).toBe(0);
    expect((tab.locks?.pending() ?? 0) + (tab.locks?.held() ?? 0)).toBe(0);
  });
});

// A hidden page holds no claim: asked for while it is hidden, its requests wait, claim nothing and
// set no timer, and start once it is shown. Hidden while its claim waits for a token or for the
// lock, the claim is called off - the timer goes, the lock goes back or the request for it leaves
// the queue - and its requests stay waiting, each still owed, until it is shown again.
test("a hidden page holds no claim and starts nothing; its requests start once it is shown", async () => {
  await onFakeClock(async () => {
    const shared = browser();
    const busy = openTab(shared);
    const tab = openTab(shared, { shown: false });

    // Hidden from the start.
    const first = Array.from({ length: 3 }, () => tab.ask("recovery"));
    await settle(shared);
    expect(tab.storage.mostTransactions()).toBe(0);
    expect(tab.locks?.most()).toBe(0);
    expect(timersOut()).toBe(0);
    await runTo(shared, Date.now() + 10_000);
    expect(first.map((asked) => asked.startedAt)).toEqual([undefined, undefined, undefined]);
    tab.show(true);
    await settle(shared);
    expect(first.map((asked) => asked.startedAt)).toEqual(Array(3).fill(Date.now()));

    // Hidden while its claim waits for a token.
    const second = Array.from({ length: 3 }, () => tab.ask("recovery"));
    await settle(shared);
    expect(second.map((asked) => asked.startedAt !== undefined)).toEqual([true, false, false]);
    expect(tab.locks?.held()).toBe(1);
    expect(timersOut()).toBe(1);
    tab.show(false);
    await settle(shared);
    expect(tab.locks?.held()).toBe(0);
    expect(timersOut()).toBe(0);
    await runTo(shared, Date.now() + 10_000);
    expect(second.map((asked) => [asked.startedAt !== undefined, asked.error])).toEqual([
      [true, undefined],
      [false, undefined],
      [false, undefined],
    ]);

    // Hidden while its claim waits for the lock another tab holds through its token wait.
    for (let n = 0; n < 5; n += 1) busy.ask("recovery");
    await settle(shared);
    expect(busy.locks?.held()).toBe(1);
    tab.show(true);
    await settle(shared);
    expect(tab.locks?.pending()).toBe(1);
    tab.show(false);
    await settle(shared);
    expect(tab.locks?.pending()).toBe(0);

    // Shown again, it claims again, and its two requests start.
    tab.show(true);
    await runUntil(
      shared,
      () => second.every((asked) => asked.startedAt !== undefined),
      "the hidden tab's requests started"
    );
  });
});

// A tab that closes - the browser takes back the lock it held through its token wait, and drops
// the request for the lock it was still waiting for - holds up no other tab: no transaction was
// open through the wait, so the record is as it was, and the next tab in line starts when the
// token the closed tab waited for is ready.
test("a tab that closes holding or waiting for the lock holds up no other tab", async () => {
  await onFakeClock(async () => {
    const shared = browser();
    const holder = openTab(shared);
    const waiter = openTab(shared);
    const last = openTab(shared);
    for (let n = 0; n < 4; n += 1) holder.ask("recovery");
    await runUntil(shared, () => shared.starts.length === 4, "the four started");
    const t0 = Date.now();
    const holders = holder.ask("recovery");
    await settle(shared);
    const waiters = waiter.ask("recovery");
    await settle(shared);
    const lasts = last.ask("recovery");
    await settle(shared);
    expect(holder.locks?.held()).toBe(1);
    expect(waiter.locks?.pending()).toBe(1);
    expect(last.locks?.pending()).toBe(1);

    holder.close();
    waiter.close();
    await runUntil(shared, () => lasts.startedAt !== undefined, "the last tab's request started");
    expect(lasts.startedAt).toBe(t0 + ADMISSION_REFILL_MS);
    await runTo(shared, Date.now() + 10_000);
    expect([holders.startedAt, waiters.startedAt]).toEqual([undefined, undefined]);
  });
});

// Storage that refuses - IndexedDB absent, refusing to open, or refusing the record's transaction
// - holds every background request: none starts, ever, and the page is told once (its notice),
// as is a listener that subscribes after. Each request can still be called off.
test("an IndexedDB that refuses holds every request and says so once", async () => {
  await onFakeClock(async () => {
    const newerVersion = new IDBFactory();
    await settled(newerVersion.open(ADMISSION_DATABASE, 2));
    const refusingTransactions = new IDBFactory();
    const cases: [string, IDBFactory | undefined][] = [
      ["absent", undefined],
      [
        "throws on open",
        {
          open() {
            throw new DOMException("The user denied permission.", "SecurityError");
          },
        } as unknown as IDBFactory,
      ],
      ["fails to open", newerVersion],
      [
        "refuses the transaction",
        {
          open(name: string, version?: number) {
            const request = refusingTransactions.open(name, version);
            request.addEventListener("success", () => {
              request.result.transaction = () => {
                throw new DOMException("The disk is full.", "QuotaExceededError");
              };
            });
            return request;
          },
        } as unknown as IDBFactory,
      ],
    ];
    const logged = quietConsoleError();
    try {
      for (const [what, factory] of cases) {
        const admission = new BackgroundAdmission({
          indexedDB: factory,
          locks: undefined,
          now: () => Date.now(),
          visibility: { isFocused: () => true, subscribe: () => () => {} },
          wait: sleep,
        });
        const told: string[] = [];
        admission.onStorageRefused(() => told.push(what));
        const controllers = Array.from({ length: 3 }, () => new AbortController());
        const outcomes: unknown[] = [];
        for (const controller of controllers) {
          void admission.admit({ origin: "recovery", signal: controller.signal }).then(
            () => outcomes.push("started"),
            (error: unknown) => outcomes.push(error)
          );
        }
        await turnsUntil(`told that IndexedDB ${what}`, () => told.length > 0);
        void admission.admit({ origin: "targeted" }).then(() => outcomes.push("started"));
        jest.advanceTimersByTime(10_000);
        for (let n = 0; n < 20; n += 1) await turn();
        expect(outcomes).toEqual([]);
        expect(timersOut()).toBe(0);
        expect(told).toEqual([what]);
        const late: string[] = [];
        admission.onStorageRefused(() => late.push(what));
        expect(late).toEqual([what]);
        const reason = new Error("called off");
        for (const controller of controllers) controller.abort(reason);
        await turn();
        expect(outcomes).toEqual([reason, reason, reason]);
      }
      expect(logged).toHaveBeenCalledTimes(cases.length);
    } finally {
      logged.mockRestore();
    }
  });
});

// The page's one admission is built from the page's own: `globalThis.indexedDB`, the browser's
// locks where it has them (happy-dom has none, as a plain-HTTP origin has none), `Date.now`, a
// timer, and TanStack's `focusManager` - the visibility the refresh scheduler reads - so a page
// TanStack sees hidden claims nothing, and claims once it is shown.
test("the page's admission holds its requests while TanStack's focusManager says the page is hidden", async () => {
  await onFakeClock(async () => {
    setPageHidden(true);
    try {
      let startedAt: number | undefined;
      // Unlike ordinary UI rows, exercise the page's real admission, not the preload's grant.
      void BackgroundAdmission.prototype.admit
        .call(backgroundAdmission, { origin: "targeted" })
        .then((admission) => {
          startedAt = Date.now();
          admission.started();
        });
      for (let n = 0; n < 20; n += 1) await turn();
      jest.advanceTimersByTime(10_000);
      for (let n = 0; n < 20; n += 1) await turn();
      expect(startedAt).toBeUndefined();
      expect(timersOut()).toBe(0);
      setPageHidden(false);
      const shownAt = Date.now();
      await turnsUntil("the page's request started once shown", () => startedAt !== undefined, {
        each: () => jest.advanceTimersByTime(1),
      });
      expect((startedAt ?? Number.NaN) - shownAt).toBeLessThanOrEqual(ADMISSION_REFILL_MS + 1);
    } finally {
      restorePageVisibility();
    }
  });
});
