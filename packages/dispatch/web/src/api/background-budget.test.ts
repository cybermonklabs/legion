import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { setImmediate as nextTask } from "node:timers/promises";
import { QueryObserver } from "@tanstack/react-query";
import { IDBFactory } from "fake-indexeddb";

import { quietConsoleError } from "../__tests__/act-warnings";
import { restorePageVisibility, setPageHidden } from "../__tests__/page-visibility";
import { resetReadObservation } from "../lib/read-observation";
import { BackgroundBudget, limitBackgroundReads } from "./background-budget";
import { createApiClient, REQUEST_DEADLINE_MS } from "./client";
import { DispatchQueryClient, readAfresh } from "./query-client";
import { owedRefreshes, refreshQueries, trackQueryFetches } from "./query-refresh";

const realImmediate = globalThis.setImmediate;
const realDatabases = globalThis.indexedDB;

const MINUTE = 60_000;
const LIMIT = 120;

class TestLocks {
  #last: Promise<unknown> = Promise.resolve();

  request<T>(_name: string, { signal }: { signal: AbortSignal }, run: () => Promise<T>) {
    const before = this.#last;
    const { promise, resolve, reject } = Promise.withResolvers<T>();
    let held = false;
    signal.addEventListener("abort", () => {
      if (!held) reject(signal.reason);
    });
    this.#last = before.then(async () => {
      if (signal.aborted) return;
      held = true;
      await run().then(resolve, reject);
    });
    return promise;
  }
}

let network: ReturnType<typeof spyOn>;
let sent: { readonly at: number; readonly path: string; readonly read: string | null }[] = [];
const stops: (() => void)[] = [];

function giveLocks(locks: TestLocks | undefined): void {
  Object.defineProperty(navigator, "locks", { configurable: true, value: locks });
}

beforeEach(() => {
  jest.useFakeTimers();
  globalThis.setImmediate = realImmediate;
  globalThis.indexedDB = new IDBFactory();
  resetReadObservation();
  giveLocks(new TestLocks());
  sent = [];
  network = spyOn(globalThis, "fetch").mockImplementation((async (
    path: string,
    init?: RequestInit
  ) => {
    const read = new Headers(init?.headers).get("Dispatch-Web-Read");
    sent.push({ at: Date.now(), path: path.split("?")[0] ?? "", read });
    return Response.json({});
  }) as typeof fetch);
});

afterEach(async () => {
  limitBackgroundReads(undefined);
  for (const stop of stops.splice(0)) stop();
  await advance(2_000);
  network.mockRestore();
  restorePageVisibility();
  Reflect.deleteProperty(navigator, "locks");
  globalThis.indexedDB = realDatabases;
  jest.useRealTimers();
});

async function advance(ms: number, step = 50): Promise<void> {
  for (let elapsed = 0; elapsed < ms; elapsed += step) {
    jest.advanceTimersByTime(Math.min(step, ms - elapsed));
    for (let turn = 0; turn < 12; turn += 1) await nextTask();
  }
}

function page(): DispatchQueryClient {
  const client = new DispatchQueryClient();
  client.mount();
  trackQueryFetches(client);
  stops.push(() => {
    client.unmount();
    client.clear();
  });
  return client;
}

const issueQuery = (key: string) => ({
  queryFn: () => createApiClient().getIssueSummary(key),
  queryKey: ["issue", key],
  retry: false,
  staleTime: 30_000,
});

async function pageOf(count: number): Promise<DispatchQueryClient> {
  const client = page();
  for (let index = 0; index < count; index += 1) {
    stops.push(new QueryObserver(client, issueQuery(`CORE-${index}`)).subscribe(() => undefined));
  }
  await advance(2_000);
  expect(sent.map(({ read }) => read)).toEqual(Array.from({ length: count }, () => "initial"));
  sent = [];
  limitBackgroundReads(new BackgroundBudget());
  return client;
}

function mostInAMinute(starts: readonly number[]): number {
  const sorted = [...starts].sort((first, second) => first - second);
  let most = 0;
  let from = 0;
  sorted.forEach((at, index) => {
    while ((sorted[from] as number) <= at - MINUTE) from += 1;
    most = Math.max(most, index - from + 1);
  });
  return most;
}

for (const [name, locks] of [
  ["with Web Locks", true],
  ["without Web Locks", false],
] as const) {
  test(`two tabs start at most ${LIMIT} background reads in any rolling minute, ${name}`, async () => {
    giveLocks(locks ? new TestLocks() : undefined);
    const client = await pageOf(150);
    const other = new BackgroundBudget();
    const otherStarts: number[] = [];
    let open = true;
    const otherTab = (async () => {
      while (open) {
        const granted = await other.claim(() => 3);
        for (let start = 0; start < granted; start += 1) otherStarts.push(Date.now());
      }
    })();
    for (let second = 0; second < 180; second += 1) {
      refreshQueries(client);
      await advance(1_000);
    }
    open = false;
    await advance(2_000);
    await otherTab;
    const own = sent.map(({ at }) => at);
    const most = mostInAMinute([...own, ...otherStarts]);
    expect(most).toBeLessThanOrEqual(LIMIT);
    expect(most).toBeGreaterThan(100);
    expect(own.length).toBeGreaterThan(30);
    expect(otherStarts.length).toBeGreaterThan(30);
  }, 120_000);
}

test("a person's reads start at once while the budget is empty, and pay what the page owes them", async () => {
  const client = await pageOf(60);
  refreshQueries(client);
  await advance(100);
  const held = owedRefreshes(client);
  expect(held).toBeGreaterThan(20);
  const before = sent.length;

  stops.push(new QueryObserver(client, issueQuery("CORE-59")).subscribe(() => undefined));
  stops.push(new QueryObserver(client, issueQuery("NEW-1")).subscribe(() => undefined));
  void client.invalidateQueries({ queryKey: ["issue", "CORE-58"] });
  void createApiClient().createIssue({ project: "CORE", title: "Write" }, { key: "write-1" });
  await advance(50);

  const at = Date.now();
  const own = sent.slice(before).filter(({ read }) => read !== "background");
  expect(own.map(({ path }) => path).sort()).toEqual([
    "/api/v1/issues",
    "/api/v1/issues/CORE-58/summary",
    "/api/v1/issues/CORE-59/summary",
    "/api/v1/issues/NEW-1/summary",
  ]);
  for (const read of own) expect(at - read.at).toBeLessThanOrEqual(50);

  await advance(60_000);
  expect(owedRefreshes(client)).toBe(0);
  const background = sent.filter(({ read }) => read === "background").map(({ path }) => path);
  expect(background).toHaveLength(58);
  expect(background).not.toContain("/api/v1/issues/CORE-58/summary");
  expect(background).not.toContain("/api/v1/issues/CORE-59/summary");
});

test("each read past the burst starts later, one after another, and none is lost", async () => {
  const client = await pageOf(50);
  const asked = Date.now();
  refreshQueries(client);
  await advance(200);
  expect(sent).toHaveLength(30);
  expect(client.isFetching()).toBe(0);
  expect(owedRefreshes(client)).toBe(20);
  await advance(20_000);
  expect(new Set(sent.map(({ path }) => path)).size).toBe(50);
  expect(sent).toHaveLength(50);
  expect(owedRefreshes(client)).toBe(0);
  expect((sent.at(-1)?.at ?? 0) - asked).toBeGreaterThanOrEqual(19 * 750);
});

test("a hidden page starts none, keeps what it owes and leaves the turn to another tab", async () => {
  const client = await pageOf(50);
  refreshQueries(client);
  await advance(200);
  setPageHidden(true);
  await advance(100);
  const before = sent.length;
  let turnIsFree = false;
  const { signal } = new AbortController();
  void navigator.locks.request("dispatch-background-reads", { signal }, async () => {
    turnIsFree = true;
  });
  await advance(25_000);
  expect(turnIsFree).toBe(true);
  expect(sent).toHaveLength(before);
  expect(owedRefreshes(client)).toBe(50 - before);
  setPageHidden(false);
  await advance(1_000);
  expect(sent).toHaveLength(50);
  expect(new Set(sent.map(({ path }) => path)).size).toBe(50);
});

test("the window's focus and the network's return start their reads within the budget", async () => {
  const client = await pageOf(60);
  await advance(31_000, 1_000);
  window.dispatchEvent(new Event("visibilitychange"));
  await advance(200);
  expect(sent).toHaveLength(30);
  window.dispatchEvent(new Event("offline"));
  window.dispatchEvent(new Event("online"));
  await advance(30_000);
  expect(sent).toHaveLength(60);
  expect(owedRefreshes(client)).toBe(0);
});

test("reads that wait for the network start within the budget once it is back", async () => {
  const client = await pageOf(150);
  window.dispatchEvent(new Event("offline"));
  refreshQueries(client);
  await advance(150_000, 250);
  expect(sent).toEqual([]);
  window.dispatchEvent(new Event("online"));
  await advance(120_000, 250);
  expect(mostInAMinute(sent.map(({ at }) => at))).toBeLessThanOrEqual(LIMIT);
  expect(new Set(sent.map(({ path }) => path)).size).toBe(150);
});

test("each further request of a background read claims a start of its own, and its wait is no silence of Dispatch", async () => {
  let claims = 0;
  const { promise: granted, resolve: grant } = Promise.withResolvers<number>();
  const client = page();
  const api = createApiClient();
  const observer = new QueryObserver(client, {
    queryFn: async () => [await api.listAgents(), await api.getIssueSummary("CORE-1")].length,
    queryKey: ["two requests"],
    retry: 1,
    retryDelay: 100,
  });
  stops.push(observer.subscribe(() => undefined));
  await advance(3_000);
  sent = [];
  limitBackgroundReads({
    claim: () => {
      claims += 1;
      return claims === 2 ? granted : Promise.resolve(1);
    },
  });
  network.mockImplementationOnce((async () => {
    sent.push({ at: Date.now(), path: "refused", read: "background" });
    return Response.json({ error: "busy" }, { status: 503 });
  }) as unknown as typeof fetch);
  refreshQueries(client);
  await advance(REQUEST_DEADLINE_MS + 5_000, 500);
  expect(sent).toHaveLength(1);
  expect(observer.getCurrentResult().fetchStatus).toBe("fetching");
  grant(1);
  await advance(200);
  expect(sent.map(({ read }) => read).slice(0, 2)).toEqual(["background", "background"]);
  expect(observer.getCurrentResult()).toMatchObject({ failureCount: 0, isError: false });
});

for (const [name, ask] of [
  ["a refetch", (client) => void client.invalidateQueries({ queryKey: ["agents"] })],
  ["a read after an own write", (client) => void readAfresh(client, ["agents"])],
  [
    "a view that opens",
    (client) => {
      const options = { queryFn: () => createApiClient().listAgents(), queryKey: ["agents"] };
      stops.push(new QueryObserver(client, options).subscribe(() => undefined));
    },
  ],
] as const satisfies readonly [string, (client: DispatchQueryClient) => void][]) {
  test(`${name} ends the wait of a background request of the same read`, async () => {
    const client = page();
    const observer = new QueryObserver(client, {
      queryFn: () => createApiClient().listAgents(),
      queryKey: ["agents"],
      refetchInterval: 60_000,
      retry: false,
    });
    stops.push(observer.subscribe(() => undefined));
    await advance(3_000);
    sent = [];
    limitBackgroundReads({
      claim: (_want, signal) => {
        const { promise, reject } = Promise.withResolvers<number>();
        signal?.addEventListener("abort", () => reject(signal.reason));
        return promise;
      },
    });
    await advance(58_000, 500);
    expect(observer.getCurrentResult().fetchStatus).toBe("fetching");
    expect(sent).toEqual([]);
    ask(client);
    await advance(50);
    expect(sent[0]?.read).toBe("interactive");
  });
}

test("a tab that IndexedDB refuses keeps to a budget of its own, and says so", async () => {
  const quiet = quietConsoleError();
  const open = spyOn(indexedDB, "open").mockImplementation(() => {
    throw new DOMException("The operation is insecure.", "SecurityError");
  });
  try {
    const client = await pageOf(50);
    refreshQueries(client);
    await advance(200);
    expect(sent).toHaveLength(30);
    await advance(16_000);
    expect(sent).toHaveLength(50);
    expect(String(quiet.mock.calls[0]?.[0])).toContain("IndexedDB refused the budget");
    expect(quiet.mock.calls).toHaveLength(1);
  } finally {
    open.mockRestore();
    quiet.mockRestore();
  }
});

test("a clock that steps back adds no start and holds none for longer", async () => {
  const budget = new BackgroundBudget();
  const claimed = budget.claim(() => 30);
  await advance(50);
  expect(await claimed).toBe(30);
  jest.setSystemTime(Date.now() - 3_600_000);
  let next = 0;
  void budget
    .claim(() => 5)
    .then((granted) => {
      next = granted;
    });
  await advance(600);
  expect(next).toBe(0);
  await advance(300);
  expect(next).toBe(1);
});
