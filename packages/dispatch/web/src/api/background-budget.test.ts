import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { setImmediate as nextTask } from "node:timers/promises";
import type { DispatchEvent, IssueSummary } from "@legion/contracts";
import { InfiniteQueryObserver, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, render, renderHook } from "@testing-library/react";
import { IDBFactory } from "fake-indexeddb";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { quietConsoleError } from "../__tests__/act-warnings";
import { referencedByPageAt } from "../__tests__/graph-fixture";
import { installIntersectionObserver } from "../__tests__/intersection-observer";
import { installFakeLiveSockets } from "../__tests__/live-socket-harness";
import { restorePageVisibility, setPageHidden } from "../__tests__/page-visibility";
import { useSubagentTranscript } from "../features/agent-view/useSubagentTranscript";
import { readWholeTree } from "../features/conversation-tree/useConversationTree";
import { issuePageOf } from "../features/project/issue-page-fixture";
import {
  AGENT_REGISTRY_POLL_MS,
  AgentRegistryPoller,
  useAgentStates,
} from "../features/refs/agent-registry";
import { ReadsTogether } from "../features/refs/reference-reads-together";
import { comments, ISSUE, REFERENCE } from "../features/refs/referenced-by-list-fixture";
import {
  referencedByPagesQuery,
  referencedByRead,
  referencedByWindow,
} from "../features/refs/referenced-by-pages";
import { useQueriesOnScreen } from "../hooks/useQueriesOnScreen";
import { resetReadObservation } from "../lib/read-observation";
import { BACKGROUND_REFILL_MS, BackgroundBudget } from "./background-budget";
import { createApiClient, isReadRefusal, REQUEST_DEADLINE_MS } from "./client";
import { useEventFeed } from "./event-feed";
import { everyIssue } from "./issue-pages";
import { liveSocketFor } from "./live-socket";
import { issueQuery as issueRead, whoAmIQuery } from "./queries";
import { askSignInAgain, DispatchQueryClient, readAfresh } from "./query-client";
import { owedRefreshes, ownQuery, refreshQueries, trackQueryFetches } from "./query-refresh";
import {
  BACKGROUND_BURST,
  backgroundRead,
  claimedRead,
  limitBackgroundReads,
  readingAs,
} from "./read-purpose";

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

async function emptyBudget(): Promise<void> {
  const budget = new BackgroundBudget();
  const emptied = budget.claim(() => [BACKGROUND_BURST]);
  await advance(50);
  expect(await emptied).toBe(BACKGROUND_BURST);
  limitBackgroundReads(budget);
}

function grantOnly(starts: number): void {
  let left = starts;
  limitBackgroundReads({
    claim: (costs, signal) => {
      const { promise, reject, resolve } = Promise.withResolvers<number>();
      signal?.addEventListener("abort", () => reject(signal.reason));
      const [first = 0] = costs();
      if (first <= left) {
        left -= first;
        resolve(first);
      }
      return promise;
    },
  });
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
    const client = await pageOf(60);
    const other = new BackgroundBudget();
    const otherStarts: number[] = [];
    let open = true;
    const otherTab = (async () => {
      while (open) {
        const granted = await other.claim(() => [1, 1, 1]);
        for (let start = 0; start < granted; start += 1) otherStarts.push(Date.now());
      }
    })();
    for (let second = 0; second < 75; second += 1) {
      refreshQueries(client);
      await advance(1_000, 250);
    }
    open = false;
    await advance(2_000, 250);
    await otherTab;
    const own = sent.map(({ at }) => at);
    const most = mostInAMinute([...own, ...otherStarts]);
    expect(most).toBeLessThanOrEqual(LIMIT);
    expect(most).toBeGreaterThan(100);
    expect(own.length).toBeGreaterThan(10);
    expect(otherStarts.length).toBeGreaterThan(10);
  });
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
  const client = await pageOf(60);
  window.dispatchEvent(new Event("offline"));
  refreshQueries(client);
  await advance(40_000, 250);
  expect(sent).toEqual([]);
  window.dispatchEvent(new Event("online"));
  await advance(250);
  expect(sent.length).toBeLessThanOrEqual(BACKGROUND_BURST);
  await advance(40_000, 250);
  expect(new Set(sent.map(({ path }) => path)).size).toBe(60);
});

test("the window's focus and the network's return end no wait of a background read", async () => {
  const client = page();
  const query = { ...issueQuery("CORE-1"), retry: 1, retryDelay: 100, staleTime: 0 };
  stops.push(new QueryObserver(client, query).subscribe(() => undefined));
  await advance(3_000);
  sent = [];
  grantOnly(1);
  network.mockImplementationOnce((async () => {
    sent.push({ at: Date.now(), path: "refused", read: "background" });
    return Response.json({ error: "busy" }, { status: 503 });
  }) as unknown as typeof fetch);
  refreshQueries(client);
  await advance(500);
  expect(sent).toHaveLength(1);
  for (const event of ["visibilitychange", "offline", "online"]) {
    window.dispatchEvent(new Event(event));
    await advance(100);
    expect({ event, sent: sent.length }).toEqual({ event, sent: 1 });
  }
});

function refuseEveryRead(): void {
  network.mockImplementation((async () => {
    sent.push({ at: Date.now(), path: "refused", read: "background" });
    return Response.json({ code: "ISSUE_NOT_FOUND", error: "issue not found" }, { status: 404 });
  }) as unknown as typeof fetch);
}

test("an issue read the server refuses ends at its first refusal, with no retry waiting for a start", async () => {
  const client = page();
  const observer = new QueryObserver(client, { ...issueRead("CORE-1"), staleTime: 0 });
  stops.push(observer.subscribe(() => undefined));
  await advance(3_000);
  expect(observer.getCurrentResult().status).toBe("success");
  sent = [];
  grantOnly(1);
  refuseEveryRead();
  refreshQueries(client);
  await advance(2_000);
  expect(sent).toHaveLength(1);
  const { error, status } = observer.getCurrentResult();
  expect({ refused: isReadRefusal(error), status }).toEqual({ refused: true, status: "error" });
});

test("a reader that mounts within 30 s of a refused issue read takes that refusal, and a later one asks again", async () => {
  const client = page();
  refuseEveryRead();
  const mount = () => {
    const observer = new QueryObserver(client, issueRead("CORE-1"));
    stops.push(observer.subscribe(() => undefined));
    return observer.getCurrentResult().status;
  };
  expect(mount()).toBe("pending");
  await advance(1_000);
  expect(mount()).toBe("error");
  await advance(1_000);
  expect(sent).toHaveLength(1);
  await advance(30_000, 1_000);
  expect(mount()).toBe("pending");
  await advance(1_000);
  expect(sent).toHaveLength(2);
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

test("a list's refresh waits before it starts, for a start for each page, and a person's next page does not wait", async () => {
  const client = page();
  const observer = new InfiniteQueryObserver(client, {
    getNextPageParam: (_last, pages) => pages.length,
    initialPageParam: 0,
    queryFn: ({ pageParam }) => createApiClient().getIssueSummary(`PAGE-${pageParam}`),
    queryKey: ["issue", "pages"],
    retry: false,
  });
  stops.push(observer.subscribe(() => undefined));
  await advance(50);
  for (let more = 0; more < 2; more += 1) {
    void observer.fetchNextPage();
    await advance(50);
  }
  await advance(3_000);
  const pages = () => sent.map(({ path, read }) => `${read} ${path.split("/")[4]}`);
  sent = [];
  await emptyBudget();
  refreshQueries(client);
  await advance(1_600);
  expect(sent).toEqual([]);
  expect(client.isFetching()).toBe(0);

  void observer.fetchNextPage({ cancelRefetch: false });
  await advance(50);
  expect(pages()).toEqual(["interactive PAGE-3"]);
  sent = [];
  await advance(4_000);
  expect(pages()).toEqual([0, 1, 2, 3].map((number) => `background PAGE-${number}`));
  expect((sent.at(-1)?.at ?? 0) - (sent[0]?.at ?? 0)).toBeLessThanOrEqual(50);
});

test("a read that an event names takes the budget's next start while a list of twelve pages waits for its own", async () => {
  const client = page();
  const list = new InfiniteQueryObserver(client, {
    getNextPageParam: (_last, pages) => pages.length,
    initialPageParam: 0,
    queryFn: ({ pageParam }) => createApiClient().getIssueSummary(`PAGE-${pageParam}`),
    queryKey: ["issue", "pages"],
    retry: false,
  });
  stops.push(list.subscribe(() => undefined));
  stops.push(new QueryObserver(client, issueQuery("TITLE")).subscribe(() => undefined));
  await advance(50);
  for (let more = 0; more < 11; more += 1) {
    void list.fetchNextPage();
    await advance(50);
  }
  await advance(3_000);
  await emptyBudget();
  sent = [];
  refreshQueries(client, [{ queryKey: ["issue", "pages"] }]);
  await advance(200);
  const named = Date.now();
  refreshQueries(client, [], [{ queryKey: ["issue", "TITLE"] }]);
  await advance(12_000);
  expect(sent.map(({ path }) => path.split("/")[4])).toEqual([
    "TITLE",
    ...Array.from({ length: 12 }, (_, number) => `PAGE-${number}`),
  ]);
  expect((sent[0]?.at ?? 0) - named).toBeLessThanOrEqual(BACKGROUND_REFILL_MS + 50);
});

test("a refresh of a conversation's tree claims one start for each page, and each page uses one", async () => {
  network.mockImplementation((async (path: string, init?: RequestInit) => {
    const cursor = new URL(path, "http://localhost").searchParams.get("cursor");
    const read = new Headers(init?.headers).get("Dispatch-Web-Read");
    sent.push({ at: Date.now(), path: cursor ?? "first", read });
    const next = cursor === null ? "second" : cursor === "second" ? "third" : null;
    return Response.json({ cursor: next, nodes: [] });
  }) as unknown as typeof fetch);
  const client = page();
  const tree = new QueryObserver(client, {
    queryFn: ({ signal }) => readWholeTree("CORE-1", signal),
    queryKey: ["conversation-tree", "CORE-1"],
  });
  stops.push(tree.subscribe(() => undefined));
  await advance(3_000);
  const claims: (readonly number[])[] = [];
  limitBackgroundReads({
    claim: async (costs) => {
      const asked = costs();
      claims.push(asked);
      return asked[0] ?? 0;
    },
  });
  sent = [];
  refreshQueries(client);
  await advance(1_000);
  expect(sent.map(({ path, read }) => [path, read])).toEqual([
    ["first", "background"],
    ["second", "background"],
    ["third", "background"],
  ]);
  expect(claims).toEqual([[3]]);
});

test("no other read's many requests hold up the pages of a whole comment list that an event names", async () => {
  const stored = { answersAfter: 0, rows: 15_916 };
  network.mockImplementation((async (path: string, init?: RequestInit) => {
    const { pathname, searchParams } = new URL(path, "http://dispatch.test");
    const read = new Headers(init?.headers).get("Dispatch-Web-Read");
    if (!pathname.endsWith("/comments")) {
      sent.push({ at: Date.now(), path: "link", read });
      return Response.json({});
    }
    const offset = Number(searchParams.get("offset"));
    const limit = Number(searchParams.get("limit"));
    sent.push({ at: Date.now(), path: `comments ${offset}`, read });
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, stored.answersAfter);
    await promise;
    const length = Math.max(0, Math.min(limit, stored.rows - offset));
    const items = Array.from({ length }, (_, index) => ({ id: `comment-${offset + index}` }));
    return Response.json({ items, limit, offset, total: stored.rows });
  }) as typeof fetch);
  const client = page();
  const comments = new QueryObserver(client, {
    queryFn: () => createApiClient().listComments("CORE-1"),
    queryKey: ["comments", "CORE-1"],
    retry: false,
  });
  const links = Array.from({ length: 60 }, (_, index) => `LINK-${index}`);
  const targets = new QueryObserver(client, {
    queryFn: () => Promise.all(links.map((link) => createApiClient().getIssueSummary(link))),
    queryKey: ["reference-targets", links],
    retry: false,
  });
  stops.push(
    comments.subscribe(() => undefined),
    targets.subscribe(() => undefined)
  );
  await advance(3_000);
  limitBackgroundReads(new BackgroundBudget());
  const refreshed = async (rows: number, answersAfter = 0) => {
    Object.assign(stored, { answersAfter, rows });
    sent = [];
    const named = Date.now();
    refreshQueries(
      client,
      [],
      [{ queryKey: ["comments", "CORE-1"] }, { queryKey: ["reference-targets"] }]
    );
    await advance(70_000, 250);
    expect(comments.getCurrentResult().data).toHaveLength(rows);
    expect(sent.filter(({ path }) => path === "link")).toHaveLength(links.length);
    return sent
      .filter(({ path }) => path !== "link")
      .map(({ at, path, read }) => ({
        path,
        read,
        soon: at - named <= answersAfter + 3 * BACKGROUND_REFILL_MS,
      }));
  };
  const pages = (...offsets: number[]) =>
    offsets.map((offset) => ({ path: `comments ${offset}`, read: "background", soon: true }));

  expect(await refreshed(19_990)).toEqual(pages(0, 4_999, 9_998, 14_997));
  expect(await refreshed(20_010)).toEqual(pages(0, 4_999, 9_998, 14_997, 19_996));
  expect(await refreshed(20_011, 5_000)).toEqual(pages(0, 4_999, 9_998, 14_997, 19_996));
  expect(await refreshed(4_000)).toEqual(pages(0, 4_999, 9_998, 14_997, 19_996));
  expect(await refreshed(4_001)).toEqual(pages(0));
});

test("a whole list's read that is called off takes the starts it waits for out of the queue", async () => {
  const waiting: AbortSignal[] = [];
  limitBackgroundReads({
    claim: (_costs, signal) => {
      if (signal !== undefined) waiting.push(signal);
      const { promise, reject } = Promise.withResolvers<number>();
      signal?.addEventListener("abort", () => reject(signal.reason));
      return promise;
    },
  });
  network.mockImplementation((async () =>
    Response.json({
      items: [],
      limit: 5_000,
      offset: 0,
      total: 15_916,
    })) as unknown as typeof fetch);
  const left = new AbortController();
  const read = readingAs(claimedRead(1), () =>
    createApiClient().listComments("CORE-1", undefined, left.signal)
  );
  await advance(100);
  expect(waiting.map(({ aborted }) => aborted)).toEqual([false, false, false]);
  left.abort(new Error("left the page"));
  await expect(read).rejects.toThrow("left the page");
  expect(waiting.map(({ aborted }) => aborted)).toEqual([true, true, true]);
});

test("Show more in a Referenced-by list starts at once while the list's own background read waits", async () => {
  let rows = comments(1, 105);
  network.mockImplementation((async (path: string, init?: RequestInit) => {
    const url = new URL(path, "http://dispatch.test");
    const offset = Number(url.searchParams.get("offset") ?? 0);
    const read = new Headers(init?.headers).get("Dispatch-Web-Read");
    const counts = url.pathname.endsWith("-count");
    sent.push({ at: Date.now(), path: counts ? "count" : `${offset}`, read });
    return Response.json(counts ? { count: rows.length } : referencedByPageAt(ISSUE, rows, offset));
  }) as typeof fetch);
  const client = page();
  const query = referencedByPagesQuery(REFERENCE, "details");
  stops.push(new InfiniteQueryObserver(client, query).subscribe(() => undefined));
  await advance(100);
  const list = referencedByRead(client, REFERENCE, "details").list(referencedByWindow());
  stops.push(list.open());
  for (let more = 0; more < 2; more += 1) {
    void list.press();
    await advance(100);
  }
  await advance(3_000);
  const own = () => sent.filter(({ read }) => read !== "background").map(({ path }) => path);
  const refresh = () => refreshQueries(client, [{ queryKey: query.queryKey }]);

  sent = [];
  await emptyBudget();
  refresh();
  await advance(1_600);
  expect(sent).toEqual([]);
  void list.press();
  await advance(50);
  expect(own()).toEqual(["60"]);

  limitBackgroundReads(undefined);
  rows = comments(1, 30);
  await advance(2_000);
  refresh();
  await advance(2_000);
  rows = comments(1, 105);
  sent = [];
  grantOnly(3);
  refresh();
  await advance(2_000);
  expect(sent.map(({ path }) => path).sort()).toEqual(["0", "20", "count"]);
  expect(own()).toEqual([]);
  void list.press();
  await advance(50);
  expect(own()).toEqual(["40", "60", "80"]);
});

for (const [name, ask] of [
  ["a refetch", (client) => void client.invalidateQueries({ queryKey: ["agents"] })],
  ["a read after an own write", (client) => void readAfresh(client, ["agents"])],
  [
    "a press that joins it",
    (client) => {
      const options = { queryFn: () => createApiClient().listAgents(), queryKey: ["agents"] };
      void new QueryObserver(client, options).refetch({ cancelRefetch: false });
    },
  ],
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
    grantOnly(0);
    await advance(58_000, 500);
    expect(observer.getCurrentResult().fetchStatus).toBe("fetching");
    expect(sent).toEqual([]);
    ask(client);
    await advance(50);
    expect(sent[0]?.read).toBe("interactive");
  });
}

test("an agent's name that is drawn while a poll of its state waits does not end that wait", async () => {
  const client = page();
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(MemoryRouter, null, createElement(QueryClientProvider, { client }, children));
  const drawName = () => renderHook(() => useAgentStates({ sessions: ["s-1"] }), { wrapper });
  const views = [render(createElement(AgentRegistryPoller), { wrapper }), drawName()];
  try {
    await act(() => advance(3_000));
    grantOnly(0);
    sent = [];
    await act(() => advance(AGENT_REGISTRY_POLL_MS, 250));
    expect(client.isFetching()).toBe(1);
    views.push(drawName());
    await act(() => advance(500));
    expect(client.isFetching()).toBe(1);
    expect(sent).toEqual([]);
  } finally {
    for (const view of views) view.unmount();
  }
});

test("a person's opening of a read ends the wait of each request that the read shares with others", async () => {
  network.mockImplementation((async (path: string, init?: RequestInit) => {
    const reads = new URL(path, "http://dispatch.test").searchParams.getAll("read");
    const read = new Headers(init?.headers).get("Dispatch-Web-Read");
    sent.push({ at: Date.now(), path: reads.join(" "), read });
    return Response.json({ items: reads.map((each) => ({ body: {}, read: each, status: 200 })) });
  }) as typeof fetch);
  const client = page();
  const first = new ReadsTogether();
  const second = new ReadsTogether();
  const target = (together: ReadsTogether, name: string) => ({
    queryFn: () => together.read(name),
    queryKey: ["reference", name],
  });
  const view = (together: ReadsTogether, name: string) =>
    stops.push(new QueryObserver(client, target(together, name)).subscribe(() => undefined));
  const readAgain = (...names: string[]) => {
    const named = (query: { readonly queryKey: readonly unknown[] }) =>
      names.includes(String(query.queryKey[1]));
    readingAs(backgroundRead(), () => void client.refetchQueries({ predicate: named }));
  };
  for (const together of [first, second]) together.open();
  view(first, "first-early");
  view(first, "first-late");
  view(second, "second-early");
  view(second, "second-late");
  await advance(3_000);
  grantOnly(0);
  sent = [];
  readAgain("first-early");
  readAgain("second-early");
  readAgain("first-late", "second-late");
  await advance(500);
  expect(sent).toEqual([]);
  view(first, "first-late");
  await advance(50);
  expect(sent.map(({ path, read }) => [path, read])).toContainEqual([
    "first-early first-late",
    "interactive",
  ]);
});

test("a question about the sign-in that later ones replace gives up its wait and takes no start", async () => {
  const client = page();
  stops.push(new QueryObserver(client, whoAmIQuery()).subscribe(() => undefined));
  await advance(2_000);
  expect(sent.map(({ path }) => path)).toEqual(["/auth/whoami"]);
  sent = [];
  await emptyBudget();
  for (let question = 0; question < 5; question += 1) {
    void readingAs(backgroundRead(), () => askSignInAgain(client));
    await advance(50);
  }
  await advance(10_000);
  expect(sent.map(({ path, read }) => ({ path, read }))).toEqual([
    { path: "/auth/whoami", read: "background" },
  ]);
});

test("a person's next page that cancels a list's refresh leaves the refresh owed", async () => {
  let version = 1;
  network.mockImplementation((async () => {
    const answer = { version };
    const { promise, resolve } = Promise.withResolvers<void>();
    window.setTimeout(resolve, 100);
    await promise;
    return Response.json(answer);
  }) as unknown as typeof fetch);
  const client = page();
  const observer = new InfiniteQueryObserver(client, {
    getNextPageParam: (_last, pages) => pages.length,
    initialPageParam: 0,
    queryFn: ({ pageParam }) => createApiClient().getIssueSummary(`PAGE-${pageParam}`),
    queryKey: ["people", "nodes"],
  });
  stops.push(observer.subscribe(() => undefined));
  await advance(200);
  for (let more = 0; more < 2; more += 1) {
    void observer.fetchNextPage();
    await advance(200);
  }
  await advance(3_000);
  limitBackgroundReads(new BackgroundBudget());
  version = 2;
  refreshQueries(client);
  await advance(150);
  expect(observer.getCurrentResult().fetchStatus).toBe("fetching");
  void observer.fetchNextPage();
  await advance(5_000);
  const held = observer.getCurrentResult().data?.pages as unknown as { version: number }[];
  expect(held.map((each) => each.version)).toEqual([2, 2, 2, 2]);
  expect(owedRefreshes(client)).toBe(0);
});

test("a big list's background walk holds no page slot while it waits, so a person's list starts at once", async () => {
  const rows = Array.from(
    { length: 2_000 },
    (_, index) =>
      ({
        key: `CORE-${index}`,
        rank: String(index).padStart(4, "0"),
        status: "todo",
      }) as IssueSummary
  );
  network.mockImplementation((async (path: string, init?: RequestInit) => {
    const { searchParams } = new URL(path, "http://dispatch.test");
    const limit = Number(searchParams.get("limit"));
    const offset = Number(searchParams.get("offset"));
    const read = new Headers(init?.headers).get("Dispatch-Web-Read");
    sent.push({ at: Date.now(), path: `${offset}`, read });
    return Response.json(issuePageOf(rows, { limit, offset }));
  }) as typeof fetch);
  const whole = () => everyIssue((each) => createApiClient().listIssuePage(each));
  grantOnly(1);
  void readingAs(backgroundRead(), whole);
  await advance(200);
  expect(sent.map(({ read }) => read)).toEqual(["background"]);
  let listed = 0;
  void whole().then(({ length }) => {
    listed = length;
  });
  await advance(50);
  expect(listed).toBe(2_000);
});

test("reads that an event names start first, and in each part what people write, then what the page shows, then what is off the screen", async () => {
  const screen = installIntersectionObserver();
  const client = page();
  for (const queryKey of [
    ["issue", "OFF"],
    ["issue", "SHOWN"],
    ["conversation-tree", "WORDS"],
    ["issue", "NAMED-OFF"],
    ["issue", "NAMED-SHOWN"],
    ["conversation-tree", "NAMED-WORDS"],
  ]) {
    const queryFn = () => createApiClient().getIssueSummary(queryKey[1] ?? "");
    stops.push(new QueryObserver(client, { queryFn, queryKey }).subscribe(() => undefined));
  }
  const offScreen = [
    ["issue", "OFF"],
    ["issue", "NAMED-OFF"],
  ];
  const card = renderHook(() => useQueriesOnScreen(offScreen), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  const element = document.createElement("div");
  const unwatch = card.result.current[1](element);
  try {
    await advance(3_000);
    act(() => screen.hide(element));
    await emptyBudget();
    sent = [];
    refreshQueries(client, undefined, [
      { queryKey: ["issue", "NAMED-OFF"] },
      { queryKey: ["issue", "NAMED-SHOWN"] },
      { queryKey: ["conversation-tree", "NAMED-WORDS"] },
    ]);
    await advance(6_000);
    expect(sent.map(({ path }) => path.split("/")[4])).toEqual([
      "NAMED-WORDS",
      "NAMED-SHOWN",
      "NAMED-OFF",
      "WORDS",
      "SHOWN",
      "OFF",
    ]);
    sent = [];
    refreshQueries(client);
    await advance(6_000);
    expect(sent.map(({ path }) => path.split("/")[4])).toEqual([
      "WORDS",
      "NAMED-WORDS",
      "SHOWN",
      "NAMED-SHOWN",
      "OFF",
      "NAMED-OFF",
    ]);
  } finally {
    unwatch?.();
    card.unmount();
    screen.restore();
  }
});

test("of two reads alike, the one owed for longer starts first, also when it is asked for again or an event names it later", async () => {
  const client = page();
  for (const key of ["A", "B", "C", "D"]) {
    stops.push(new QueryObserver(client, issueQuery(key)).subscribe(() => undefined));
  }
  await advance(3_000);
  await emptyBudget();
  sent = [];
  for (const key of ["A", "B", "C", "D", "A"]) {
    refreshQueries(client, [{ queryKey: ["issue", key] }]);
    await advance(20, 20);
  }
  for (const key of ["D", "C"]) {
    refreshQueries(client, [], [{ queryKey: ["issue", key] }]);
    await advance(20, 20);
  }
  await advance(5_000);
  expect(sent.map(({ path }) => path.split("/")[4])).toEqual(["C", "D", "A", "B"]);
});

test("a read that an event names while its answer is out starts first once that answer needs it", async () => {
  const client = page();
  let answer = Promise.resolve();
  const named = {
    queryFn: async () => {
      const issue = await createApiClient().getIssueSummary("NAMED");
      await answer;
      return issue;
    },
    queryKey: ["issue", "NAMED"],
  };
  stops.push(new QueryObserver(client, issueQuery("OTHER")).subscribe(() => undefined));
  stops.push(new QueryObserver(client, named).subscribe(() => undefined));
  await advance(3_000);
  const out = Promise.withResolvers<void>();
  answer = out.promise;
  void client.refetchQueries({ queryKey: named.queryKey });
  await advance(2_000);
  await emptyBudget();
  sent = [];
  refreshQueries(client, [{ queryKey: ["issue", "OTHER"] }]);
  refreshQueries(client, [], [{ queryKey: named.queryKey, when: () => true }]);
  await advance(100);
  out.resolve();
  await advance(3_000);
  expect(sent.map(({ path }) => path.split("/")[4])).toEqual(["NAMED", "OTHER"]);
});

test.each([
  { delay: 0, when: "with" },
  { delay: 50, when: "in the batch of" },
  { delay: 200, when: "after" },
])(
  "a correction of an issue's status that comes $when an incomplete replay starts before the words that the replay owes",
  async ({ delay }) => {
    const sockets = installFakeLiveSockets();
    const client = page();
    client.setQueryData(["whoami"], { event_head: "5", kind: "user", login: "alice" });
    for (const queryKey of [
      ["asks", "ASKS"],
      ["comments", "COMMENTS"],
      ["conversation-tree", "TREE"],
      ["issue-summary", "CORE-1"],
    ]) {
      const queryFn = () => createApiClient().getIssueSummary(queryKey[1] ?? "");
      stops.push(new QueryObserver(client, { queryFn, queryKey }).subscribe(() => undefined));
    }
    await advance(3_000);
    await emptyBudget();
    sent = [];
    const feed = renderHook(() => useEventFeed(), {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    });
    try {
      const socket = sockets.latest();
      act(() => socket.open());
      const { sub } = socket.subscribed("events");
      act(() => socket.receive({ type: "events_start", sub, since: "6", replay_complete: false }));
      await advance(delay);
      const event = {
        actor: { id: "bob", kind: "user" },
        created_at: "2026-09-23T00:00:00Z",
        id: 7,
        issue_key: "CORE-1",
        notify: true,
        payload: { ancestors: [], changed: ["status"], key: "CORE-1", title: "A title" },
        project: "CORE",
        seq: 7,
        type: "issue.updated",
      } as unknown as DispatchEvent;
      act(() => socket.receive({ type: "event", sub, id: "7", event }));
      await advance(5_000);
      expect(
        sent.filter(({ read }) => read === "background").map(({ path }) => path.split("/")[4])
      ).toEqual(["CORE-1", "ASKS", "COMMENTS", "TREE"]);
    } finally {
      feed.unmount();
      liveSocketFor(client).close();
      sockets.restore();
    }
  }
);

test("Try again in a subagent's transcript ends the wait of the read that the page started", async () => {
  const view = renderHook(
    ({ entry }) => useSubagentTranscript("session", "child.cursor", entry, true),
    { initialProps: { entry: "0" } }
  );
  stops.push(view.unmount);
  await act(() => advance(100));
  expect(view.result.current.read).not.toBe("loading");
  grantOnly(0);
  sent = [];
  view.rerender({ entry: "1" });
  await act(() => advance(100));
  expect(sent).toEqual([]);
  act(() => view.result.current.retry?.());
  await act(() => advance(50));
  expect(sent[0]?.read).toBe("interactive");
});

test("a subagent's transcript that a person brings to the front ends the wait of the read that the page started", async () => {
  const view = renderHook(
    ({ entry, front }) => useSubagentTranscript("session", "child.cursor", entry, front),
    { initialProps: { entry: "0", front: true } }
  );
  stops.push(view.unmount);
  await act(() => advance(100));
  expect(view.result.current.read).not.toBe("loading");
  grantOnly(0);
  sent = [];
  view.rerender({ entry: "1", front: true });
  await act(() => advance(100));
  expect(sent).toEqual([]);
  view.rerender({ entry: "1", front: false });
  view.rerender({ entry: "1", front: true });
  await act(() => advance(50));
  expect(sent[0]?.read).toBe("interactive");
});

test("a person's opening of a view that owns its read starts that read at once, and ends the wait of the page's own", async () => {
  const client = page();
  const query = { ...issueQuery("CORE-1"), retry: 1, retryDelay: 100 };
  stops.push(new QueryObserver(client, query).subscribe(() => undefined));
  const owner = ownQuery(client, query.queryKey, () => undefined);
  stops.push(owner.stop);
  await advance(3_000);

  grantOnly(1);
  network.mockImplementationOnce((async () => {
    sent.push({ at: Date.now(), path: "refused", read: "background" });
    return Response.json({ error: "busy" }, { status: 503 });
  }) as unknown as typeof fetch);
  sent = [];
  readingAs(backgroundRead(), owner.read);
  await advance(500);
  expect(sent).toHaveLength(1);
  owner.read();
  await advance(50);
  expect(sent.slice(1).map(({ read }) => read)).toEqual(["interactive"]);

  await advance(3_000);
  grantOnly(0);
  sent = [];
  readingAs(backgroundRead(), owner.read);
  await advance(100);
  expect(sent).toEqual([]);
  owner.read();
  await advance(50);
  expect(sent.map(({ read }) => read)).toEqual(["interactive"]);
});

test("a tab that IndexedDB refuses starts with an empty budget of its own, and says so", async () => {
  const quiet = quietConsoleError();
  const open = spyOn(indexedDB, "open").mockImplementation(() => {
    throw new DOMException("The operation is insecure.", "SecurityError");
  });
  try {
    const client = await pageOf(10);
    refreshQueries(client);
    await advance(500);
    expect(sent).toEqual([]);
    await advance(8_000);
    expect(sent).toHaveLength(10);
    expect(String(quiet.mock.calls[0]?.[0])).toContain("IndexedDB refused the budget");
    expect(quiet.mock.calls).toHaveLength(1);
  } finally {
    open.mockRestore();
    quiet.mockRestore();
  }
});

test("a clock that steps back adds no start and holds none for longer", async () => {
  const budget = new BackgroundBudget();
  const claimed = budget.claim(() => [30]);
  await advance(50);
  expect(await claimed).toBe(30);
  jest.setSystemTime(Date.now() - 3_600_000);
  let next = 0;
  void budget
    .claim(() => [1, 1, 1, 1, 1])
    .then((granted) => {
      next = granted;
    });
  await advance(600);
  expect(next).toBe(0);
  await advance(300);
  expect(next).toBe(1);
});
