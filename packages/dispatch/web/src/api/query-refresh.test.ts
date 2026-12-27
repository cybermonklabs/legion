import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts/dispatch-api-constants";
import {
  hashKey,
  type InfiniteData,
  InfiniteQueryObserver,
  QueryClient,
  QueryClientProvider,
  type QueryKey,
  QueryObserver,
} from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { installIntersectionObserver } from "../__tests__/intersection-observer";
import { questionsQuery } from "../features/refs/reference-target";
import type { TextSource } from "../features/refs/text-references";
import { useQueriesOnScreen } from "../features/shell/useQueriesOnScreen";
import {
  ApiError,
  isNoRoute,
  isNotOfferedYet,
  notOfferedYetError,
  type ReferenceSourceKind,
} from "./client";
import { questionMapTargets } from "./event-refresh";
import { GITHUB } from "./queries";
import { replaceQueryData } from "./query-client";
import {
  fetchOrder,
  hearRefresh,
  MIN_REFETCH_INTERVAL_MS,
  owesRefresh,
  ownQuery,
  refreshQueries,
  settleHeardRefreshes,
  subscribeHeardRefreshes,
  trackQueryFetches,
} from "./query-refresh";
import type { DispatchEvent } from "./types";

beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(() => {
  jest.useRealTimers();
});

async function settle(): Promise<void> {
  for (let index = 0; index < 20; index += 1) {
    await Promise.resolve();
  }
}

async function advance(ms: number): Promise<void> {
  for (let elapsed = 0; elapsed < ms; elapsed += 10) {
    jest.advanceTimersByTime(Math.min(10, ms - elapsed));
    await settle();
  }
}

interface ServedQuery {
  readonly starts: number[];
  readonly mostInFlight: () => number;
  readonly stop: () => void;
}

function servedQuery(
  queryClient: QueryClient,
  queryKey: QueryKey,
  latencyMs: number,
  respond: (fetch: number) => unknown = (fetch) => fetch,
  meta?: Record<string, unknown>
): ServedQuery {
  const origin = Date.now();
  const starts: number[] = [];
  let inFlight = 0;
  let most = 0;
  const observer = new QueryObserver(queryClient, {
    meta,
    queryFn: () => {
      starts.push(Date.now() - origin);
      inFlight += 1;
      most = Math.max(most, inFlight);
      const fetch = starts.length;
      const { promise, resolve } = Promise.withResolvers<unknown>();
      setTimeout(() => {
        inFlight -= 1;
        resolve(respond(fetch));
      }, latencyMs);
      return promise;
    },
    queryKey,
    retry: false,
    staleTime: 30_000,
  });
  const unsubscribe = observer.subscribe(() => {});
  return { mostInFlight: () => most, starts, stop: unsubscribe };
}

function newClient(): QueryClient {
  const queryClient = new QueryClient();
  trackQueryFetches(queryClient);
  return queryClient;
}

test("events every 100 ms fetch a read at most once a second, the last within a second of the last event", async () => {
  const queryClient = newClient();
  const origin = Date.now();
  const list = servedQuery(queryClient, ["issues", "project", "CORE"], 50);
  try {
    await advance(200);
    let lastEvent = 0;
    for (let index = 0; index < 30; index += 1) {
      refreshQueries(queryClient, [{ queryKey: ["issues", "project", "CORE"] }]);
      lastEvent = Date.now() - origin;
      await advance(100);
    }
    await advance(3_000);

    for (let index = 1; index < list.starts.length; index += 1) {
      expect(list.starts[index] - list.starts[index - 1]).toBeGreaterThanOrEqual(
        MIN_REFETCH_INTERVAL_MS
      );
    }
    const last = list.starts[list.starts.length - 1];
    expect(last).toBeGreaterThan(lastEvent);
    expect(last - lastEvent).toBeLessThanOrEqual(MIN_REFETCH_INTERVAL_MS);
    expect(list.starts.length).toBeLessThanOrEqual(5);
    expect(list.mostInFlight()).toBe(1);
  } finally {
    list.stop();
  }
});

test("events during a fetch give exactly one more fetch, once it settles", async () => {
  const queryClient = newClient();
  const detail = servedQuery(queryClient, ["issue", "CORE-1"], 400);
  try {
    for (let index = 0; index < 3; index += 1) {
      await advance(100);
      refreshQueries(queryClient, [{ exact: true, queryKey: ["issue", "CORE-1"] }]);
    }
    await advance(3_000);

    expect(detail.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS]);
    expect(detail.mostInFlight()).toBe(1);
  } finally {
    detail.stop();
  }
});

test("an older-page fetch does not lose a new comment announced during the first page's read", async () => {
  const client = newClient();
  const key: QueryKey = ["comments", "CORE-1", "threads", { view: "conversation" }];
  type Page = { readonly before: string | null; readonly comments: readonly string[] };
  let newest = ["standing"];
  const observer = new InfiniteQueryObserver<
    Page,
    Error,
    InfiniteData<Page, string | null>,
    QueryKey,
    string | null
  >(client, {
    getNextPageParam: (page) => page.before ?? undefined,
    initialPageParam: null,
    queryFn: ({ pageParam }) => {
      const answer: Page =
        pageParam === null
          ? { before: "older", comments: [...newest] }
          : { before: null, comments: ["older"] };
      const { promise, resolve } = Promise.withResolvers<Page>();
      setTimeout(() => resolve(answer), 400);
      return promise;
    },
    queryKey: key,
    retry: false,
    staleTime: Number.POSITIVE_INFINITY,
  });
  const stop = observer.subscribe(() => {});
  try {
    await advance(100);
    newest = ["new", "standing"];
    refreshQueries(client, [{ queryKey: ["comments", "CORE-1"] }]);
    await advance(300);
    const nextPage = observer.fetchNextPage();
    await advance(3_000);
    await nextPage;

    expect(observer.getCurrentResult().data?.pages.flatMap((page) => page.comments)).toEqual([
      "new",
      "standing",
      "older",
    ]);
  } finally {
    stop();
    client.clear();
  }
});

test("a refresh during a search timeout does not repeat the meaning statement", async () => {
  const starts: Record<string, readonly number[]> = {};
  const refused = (code: string) => () =>
    Promise.reject(new ApiError(503, { code, error: "the search was refused" }));
  const cases = [
    ["SEARCH_TIMEOUT", refused("SEARCH_TIMEOUT")],
    ["DATABASE_BUSY", refused("DATABASE_BUSY")],
    ["meaning_timeout", () => ({ degraded: "meaning_timeout", results: [{ id: "ACME-1" }] })],
  ] as const;
  for (const [name, respond] of cases) {
    const queryClient = newClient();
    const search = servedQuery(queryClient, ["search", "astrolabe"], 400, respond);
    try {
      await advance(100);
      refreshQueries(queryClient, [{ queryKey: ["search"] }]);
      await advance(3_000);
      starts[name] = search.starts;
    } finally {
      search.stop();
    }
  }
  expect(starts).toEqual({
    DATABASE_BUSY: [0, MIN_REFETCH_INTERVAL_MS, 2 * MIN_REFETCH_INTERVAL_MS],
    SEARCH_TIMEOUT: [0],
    meaning_timeout: [0],
  });
});

test.each([
  { name: "during the reader's retry", busy: false, refreshAfterMs: 100, correct: false },
  { name: "after a busy retry", busy: true, refreshAfterMs: 500, correct: false },
  {
    name: "after a busy retry and a post correction",
    busy: true,
    refreshAfterMs: 500,
    correct: true,
  },
])("a marked search pays a live refresh $name", async ({ busy, refreshAfterMs, correct }) => {
  const queryClient = newClient();
  const key = ["search", "astrolabe"];
  const search = servedQuery(queryClient, key, 400, (fetch) => {
    if (fetch === 1) return { degraded: "meaning_timeout", results: [{ id: "ACME-1" }] };
    if (fetch === 2 && busy) {
      return Promise.reject(new ApiError(503, { code: "DATABASE_BUSY", error: "busy" }));
    }
    return { results: [{ id: "ACME-1" }] };
  });
  try {
    await advance(2_000);
    void queryClient.refetchQueries({ queryKey: key });
    await advance(refreshAfterMs);
    if (correct) {
      replaceQueryData(queryClient, key, {
        degraded: "meaning_timeout",
        results: [{ id: "ACME-1", edited: true }],
      });
    }
    refreshQueries(queryClient, [{ queryKey: key }]);
    await advance(2_000);
    expect(search.starts).toEqual([0, 2_000, 3_000]);
  } finally {
    search.stop();
    queryClient.clear();
  }
});

test("a fetch slower than a second is fetched again the moment it settles", async () => {
  const queryClient = newClient();
  const inbox = servedQuery(queryClient, ["inbox"], 1_500);
  try {
    await advance(100);
    refreshQueries(queryClient, [{ queryKey: ["inbox"] }]);
    await advance(4_000);

    expect(inbox.starts).toHaveLength(2);
    expect(inbox.starts[1]).toBeGreaterThanOrEqual(1_500);
    expect(inbox.starts[1]).toBeLessThan(1_510);
    expect(inbox.mostInFlight()).toBe(1);
  } finally {
    inbox.stop();
  }
});

test("an idle read last fetched over a second ago is fetched at once", async () => {
  const queryClient = newClient();
  const detail = servedQuery(queryClient, ["issue", "CORE-1"], 50);
  try {
    await advance(2_000);
    refreshQueries(queryClient, [{ queryKey: ["issue", "CORE-1"] }]);
    await settle();

    expect(detail.starts).toEqual([0, 2_000]);
  } finally {
    detail.stop();
  }
});

function hideTab(): void {
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
}

function showTab(): void {
  Reflect.deleteProperty(document, "visibilityState");
  document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
}

test("a tab that shows again reads each held read once", async () => {
  const queryClient = newClient();
  const detail = servedQuery(queryClient, ["issue", "CORE-1"], 50);
  const list = servedQuery(queryClient, ["issues", "project", "CORE"], 50);
  try {
    await advance(2_000);
    hideTab();
    refreshQueries(queryClient, [{ queryKey: ["issue", "CORE-1"] }]);
    refreshQueries(queryClient, [{ queryKey: ["issues", "project", "CORE"] }]);
    await advance(MIN_REFETCH_INTERVAL_MS + 500);
    refreshQueries(queryClient, [{ queryKey: ["issue", "CORE-1"] }]);
    await advance(MIN_REFETCH_INTERVAL_MS + 500);
    expect(detail.starts).toEqual([0]);
    expect(list.starts).toEqual([0]);

    showTab();
    await advance(3_000);

    expect(detail.starts).toEqual([0, 5_000]);
    expect(list.starts).toEqual([0, 5_000]);
  } finally {
    detail.stop();
    list.stop();
    showTab();
  }
});

test("a read nothing renders is only marked stale", async () => {
  const queryClient = newClient();
  let fetched = 0;
  const unmounted = new QueryObserver(queryClient, {
    queryFn: async () => {
      fetched += 1;
      return "summary";
    },
    queryKey: ["issue-summary", "CORE-1"],
  });
  unmounted.subscribe(() => {})();
  queryClient.setQueryData(["issue-summary", "CORE-2"], "summary");
  await advance(2_000);
  fetched = 0;

  refreshQueries(queryClient, [{ queryKey: ["issue-summary"] }]);
  await advance(3_000);

  expect(fetched).toBe(0);
  expect(queryClient.getQueryState(["issue-summary", "CORE-1"])?.isInvalidated).toBe(true);
  expect(queryClient.getQueryState(["issue-summary", "CORE-2"])?.isInvalidated).toBe(true);
});

test("a live-owned read is never touched, by a target or by the whole-cache refresh", async () => {
  const queryClient = newClient();
  const live = servedQuery(queryClient, ["delivery", "timeline"], 50, undefined, { live: true });
  try {
    await advance(2_000);
    refreshQueries(queryClient, [{ queryKey: ["delivery"] }]);
    refreshQueries(queryClient);
    await advance(3_000);

    expect(live.starts).toEqual([0]);
    expect(queryClient.getQueryState(["delivery", "timeline"])?.isInvalidated).toBe(false);
  } finally {
    live.stop();
  }
});

test("the whole-cache refresh keeps the same rules: a recent fetch waits out its second, an idle read nothing renders is only marked stale", async () => {
  const queryClient = newClient();
  const projects = servedQuery(queryClient, ["projects"], 50);
  queryClient.setQueryData(["inactive-dispatch-read"], { state: "open" });
  try {
    await advance(300);
    refreshQueries(queryClient);
    await advance(3_000);

    expect(projects.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS]);
    expect(queryClient.getQueryState(["inactive-dispatch-read"])?.isInvalidated).toBe(true);
  } finally {
    projects.stop();
  }
});

test("a test of a first load's data runs on the response that lands, and fetches again only when it holds", async () => {
  const queryClient = newClient();
  const holds = servedQuery(queryClient, ["inbox"], 300, () => [{ issue_key: "CORE-1" }]);
  const lacks = servedQuery(queryClient, ["inbox", "OTHER"], 300, () => [{ issue_key: "OTHER-1" }]);
  try {
    await advance(100);
    refreshQueries(queryClient, [
      {
        queryKey: ["inbox"],
        when: (data) =>
          Array.isArray(data) &&
          data.some((row: { issue_key: string }) => row.issue_key === "CORE-1"),
      },
    ]);
    await advance(3_000);

    expect(holds.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS]);
    expect(lacks.starts).toEqual([0]);
  } finally {
    holds.stop();
    lacks.stop();
  }
});

test("a read left inside the second after a fetch an event landed in still owes that event when it is rendered again", async () => {
  const queryClient = newClient();
  const key = ["issue-summary", "CORE-1"];
  const summary = servedQuery(queryClient, key, 300);
  await advance(1_200);
  refreshQueries(queryClient, [{ exact: true, queryKey: key }]);
  await advance(100);
  refreshQueries(queryClient, [{ exact: true, queryKey: key }]);
  await advance(250);
  summary.stop();
  await advance(2_000);

  expect(summary.starts).toEqual([0, 1_200]);
  expect(queryClient.getQueryState(key)?.isInvalidated).toBe(true);
});

test("a test of a read's data while a fetch is out runs on the response that lands, not the data it replaces", async () => {
  const queryClient = newClient();
  const inbox = servedQuery(queryClient, ["inbox"], 400, (fetch) =>
    fetch === 2 ? [{ issue_key: "OTHER-1" }, { issue_key: "CORE-1" }] : [{ issue_key: "OTHER-1" }]
  );
  try {
    await advance(1_500);
    refreshQueries(queryClient, [{ queryKey: ["inbox"] }]);
    await advance(100);
    refreshQueries(queryClient, [
      {
        queryKey: ["inbox"],
        when: (data) =>
          Array.isArray(data) &&
          data.some((row: { issue_key: string }) => row.issue_key === "CORE-1"),
      },
    ]);
    await advance(3_000);

    expect(inbox.starts).toEqual([0, 1_500, 2_500]);
    expect(inbox.mostInFlight()).toBe(1);
  } finally {
    inbox.stop();
  }
});

test("ownQuery hears each refresh of its query, one already stale included, and no other", () => {
  const queryClient = new QueryClient();
  queryClient.setQueryData(["issue", "CORE-1", "steps"], { tasks: [] });
  queryClient.setQueryData(["issue", "CORE-9", "steps"], { tasks: [] });
  let heard = 0;
  const owner = ownQuery(queryClient, ["issue", "CORE-1", "steps"], () => {
    heard += 1;
  });

  refreshQueries(queryClient, [{ exact: true, queryKey: ["issue", "CORE-1", "steps"] }]);
  expect(queryClient.getQueryState(["issue", "CORE-1", "steps"])?.isInvalidated).toBe(true);
  refreshQueries(queryClient, [{ exact: true, queryKey: ["issue", "CORE-1", "steps"] }]);
  refreshQueries(queryClient, [{ exact: true, queryKey: ["issue", "CORE-9", "steps"] }]);
  expect(heard).toBe(2);
  refreshQueries(queryClient);
  expect(heard).toBe(3);

  owner.stop();
  refreshQueries(queryClient, [{ exact: true, queryKey: ["issue", "CORE-1", "steps"] }]);
  refreshQueries(queryClient);
  expect(heard).toBe(3);
});

function owing(queryClient: QueryClient): QueryKey[] {
  return queryClient
    .getQueryCache()
    .getAll()
    .filter((query) => owesRefresh(queryClient, query))
    .map((query) => query.queryKey);
}

test("an event's arrival walks no query of the cache, and each read its targets with no test reach owes it, and no other", () => {
  const queryClient = newClient();
  const keys: readonly QueryKey[] = [
    ["issue", "CORE-1"],
    ["comments", "CORE-1"],
    ["asks", "CORE-1"],
    ["issue", "CORE-2"],
    ["projects"],
  ];
  for (const queryKey of keys) queryClient.setQueryData(queryKey, "answer");
  const cache = queryClient.getQueryCache();
  const reads = spyOn(cache, "getAll");
  try {
    hearRefresh(queryClient, [
      { exact: true, queryKey: ["issue", "CORE-1"] },
      { queryKey: ["comments"] },
      { queryKey: ["asks", "CORE-1"] },
      { queryKey: ["issue", "CORE-2"], when: () => true },
    ]);
    expect(reads).not.toHaveBeenCalled();
  } finally {
    reads.mockRestore();
  }
  expect(owing(queryClient)).toEqual([
    ["issue", "CORE-1"],
    ["comments", "CORE-1"],
    ["asks", "CORE-1"],
  ]);
  settleHeardRefreshes(queryClient);
  expect(owing(queryClient)).toEqual([]);
});

test("a read the cache takes after an event's arrival owes nothing of that arrival", () => {
  const queryClient = newClient();
  queryClient.setQueryData(["issue", "CORE-1"], "answer");
  hearRefresh(queryClient, [{ queryKey: ["issue"] }]);
  queryClient.setQueryData(["issue", "CORE-2"], "written after the event");
  queryClient.removeQueries({ exact: true, queryKey: ["issue", "CORE-1"] });
  queryClient.setQueryData(["issue", "CORE-1"], "written again after the event");
  expect(owing(queryClient)).toEqual([]);
  hearRefresh(queryClient, [{ queryKey: ["issue", "CORE-2"] }]);
  expect(owing(queryClient)).toEqual([["issue", "CORE-2"]]);
  settleHeardRefreshes(queryClient);
});

test("a reader of a read's heard debt is told as an arrival records one on it and as its batch hands it over, and not for an arrival that records nothing new on it", () => {
  const queryClient = newClient();
  queryClient.setQueryData(["issue", "CORE-1"], "answer");
  queryClient.setQueryData(["projects"], "answer");
  const told = { issue: 0, projects: 0 };
  const stopIssue = subscribeHeardRefreshes(queryClient, hashKey(["issue", "CORE-1"]), () => {
    told.issue += 1;
  });
  const stopProjects = subscribeHeardRefreshes(queryClient, hashKey(["projects"]), () => {
    told.projects += 1;
  });
  hearRefresh(queryClient, [{ queryKey: ["issue"] }]);
  expect(told).toEqual({ issue: 1, projects: 0 });
  hearRefresh(queryClient, [
    { queryKey: ["issue", "CORE-1"] },
    { queryKey: ["projects"], when: () => true },
  ]);
  expect(told).toEqual({ issue: 1, projects: 0 });
  settleHeardRefreshes(queryClient);
  expect(told).toEqual({ issue: 2, projects: 0 });
  settleHeardRefreshes(queryClient);
  expect(told).toEqual({ issue: 2, projects: 0 });
  stopIssue();
  stopProjects();
  hearRefresh(queryClient, [{ queryKey: ["issue"] }, { queryKey: ["projects"] }]);
  expect(told).toEqual({ issue: 2, projects: 0 });
  settleHeardRefreshes(queryClient);
});

function queryOf(queryClient: QueryClient, queryKey: QueryKey) {
  const query = queryClient.getQueryCache().find({ exact: true, queryKey });
  if (query === undefined) throw new Error(`no query ${JSON.stringify(queryKey)}`);
  return query;
}

test("a read begun before an event the feed heard lands owed that event's refresh, and the batch's refresh reads it again a second after it began", async () => {
  const queryClient = newClient();
  const key = ["block-readiness", "artifact-1", "ship_it"];
  const read = servedQuery(queryClient, key, 50);
  try {
    await advance(10);
    hearRefresh(queryClient, [{ queryKey: ["block-readiness", "artifact-1"] }]);
    await advance(50);
    expect(queryOf(queryClient, key).state.fetchStatus).toBe("idle");
    expect(owesRefresh(queryClient, queryOf(queryClient, key))).toBe(true);
    refreshQueries(queryClient, [{ queryKey: ["block-readiness", "artifact-1"] }], { heard: true });
    settleHeardRefreshes(queryClient);
    expect(owesRefresh(queryClient, queryOf(queryClient, key))).toBe(true);
    await advance(2_000);
    expect(read.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS]);
  } finally {
    read.stop();
  }
});

test("a read begun after an event the feed heard settles that event's debt as it lands, and the batch's refresh then marks and reads nothing of it", async () => {
  const queryClient = newClient();
  const key = ["block-readiness", "artifact-1", "ship_it"];
  const read = servedQuery(queryClient, key, 50);
  try {
    await advance(60);
    hearRefresh(queryClient, [{ queryKey: ["block-readiness", "artifact-1"] }]);
    expect(owesRefresh(queryClient, queryOf(queryClient, key))).toBe(true);
    void queryOf(queryClient, key).fetch(undefined, { cancelRefetch: false });
    await advance(60);
    expect(owesRefresh(queryClient, queryOf(queryClient, key))).toBe(false);
    refreshQueries(queryClient, [{ queryKey: ["block-readiness", "artifact-1"] }], { heard: true });
    settleHeardRefreshes(queryClient);
    expect(queryOf(queryClient, key).state.isInvalidated).toBe(false);
    await advance(2_000);
    expect(read.starts).toEqual([0, 60]);
  } finally {
    read.stop();
  }
});

test("a read begun after an event's refresh was asked settles that refresh as it lands, before the interval's timer", async () => {
  const queryClient = newClient();
  const key = ["block-readiness", "artifact-1", "ship_it"];
  const read = servedQuery(queryClient, key, 50);
  try {
    await advance(60);
    refreshQueries(queryClient, [{ queryKey: ["block-readiness", "artifact-1"] }]);
    expect(owesRefresh(queryClient, queryOf(queryClient, key))).toBe(true);
    void queryOf(queryClient, key).fetch(undefined, { cancelRefetch: false });
    await advance(60);
    expect(owesRefresh(queryClient, queryOf(queryClient, key))).toBe(false);
    await advance(2_000);
    expect(read.starts).toEqual([0, 60]);
  } finally {
    read.stop();
  }
});

const INBOX: QueryKey = ["inbox"];

async function readBetween(
  queryClient: QueryClient,
  meanwhile: () => void,
  refresh: () => void
): Promise<ServedQuery> {
  const read = servedQuery(queryClient, INBOX, 50);
  await advance(60);
  hearRefresh(queryClient, [{ queryKey: INBOX }]);
  await advance(20);
  void queryOf(queryClient, INBOX).fetch(undefined, { cancelRefetch: false });
  await advance(20);
  meanwhile();
  await advance(60);
  refresh();
  settleHeardRefreshes(queryClient);
  await advance(2_000);
  return read;
}

for (const { name, meanwhile, refresh } of [
  {
    meanwhile: (queryClient: QueryClient) =>
      hearRefresh(queryClient, [{ queryKey: INBOX, when: () => true }]),
    name: "a later event whose target tests the data",
    refresh: (queryClient: QueryClient) =>
      refreshQueries(queryClient, [{ queryKey: INBOX }, { queryKey: INBOX, when: () => true }], {
        heard: true,
      }),
  },
  {
    meanwhile: () => {},
    name: "the whole cache's refresh after a gap",
    refresh: (queryClient: QueryClient) => refreshQueries(queryClient, undefined, { heard: true }),
  },
  {
    meanwhile: () => {},
    name: "a refresh asked apart from the feed's batch",
    refresh: (queryClient: QueryClient) => refreshQueries(queryClient, [{ queryKey: INBOX }]),
  },
]) {
  test(`a read begun after an event the feed heard does not pay ${name}`, async () => {
    const queryClient = newClient();
    const read = await readBetween(
      queryClient,
      () => meanwhile(queryClient),
      () => refresh(queryClient)
    );
    try {
      expect(read.starts).toEqual([0, 80, 80 + MIN_REFETCH_INTERVAL_MS]);
    } finally {
      read.stop();
    }
  });
}

for (const { name, respond, meanwhile } of [
  {
    meanwhile: () => {},
    name: "fails",
    respond: (fetch: number) => (fetch === 2 ? Promise.reject(new Error("refused")) : fetch),
  },
  {
    meanwhile: (queryClient: QueryClient) => void queryClient.cancelQueries({ queryKey: INBOX }),
    name: "a cancel takes back",
    respond: (fetch: number) => fetch,
  },
]) {
  test(`a read begun after an event the feed heard that ${name} before it lands leaves the event's refresh owed`, async () => {
    const queryClient = newClient();
    const read = servedQuery(queryClient, INBOX, 50, respond);
    try {
      await advance(60);
      hearRefresh(queryClient, [{ queryKey: INBOX }]);
      await advance(20);
      void queryOf(queryClient, INBOX)
        .fetch(undefined, { cancelRefetch: false })
        .catch(() => undefined);
      await advance(10);
      meanwhile(queryClient);
      await advance(10);
      refreshQueries(queryClient, [{ queryKey: INBOX }], { heard: true });
      settleHeardRefreshes(queryClient);
      await advance(2_000);
      expect(read.starts).toEqual([0, 80, 80 + MIN_REFETCH_INTERVAL_MS]);
    } finally {
      read.stop();
    }
  });
}

test("the scheduler's own read leaves the refresh owed while it is out, and settles it as it lands", async () => {
  const queryClient = newClient();
  const read = servedQuery(queryClient, INBOX, 50);
  try {
    await advance(MIN_REFETCH_INTERVAL_MS);
    refreshQueries(queryClient, [{ queryKey: INBOX }]);
    const query = queryOf(queryClient, INBOX);
    expect(query.state.fetchStatus).toBe("fetching");
    expect(owesRefresh(queryClient, query)).toBe(true);
    await advance(20);
    refreshQueries(queryClient, [{ queryKey: INBOX }]);
    await advance(40);
    expect(query.state.isInvalidated).toBe(false);
    expect(owesRefresh(queryClient, query)).toBe(true);
    await advance(MIN_REFETCH_INTERVAL_MS - 60);
    expect(query.state.fetchStatus).toBe("fetching");
    expect(owesRefresh(queryClient, query)).toBe(true);
    await advance(60);
    expect(owesRefresh(queryClient, query)).toBe(false);
    await advance(3 * MIN_REFETCH_INTERVAL_MS);
    expect(read.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS, 2 * MIN_REFETCH_INTERVAL_MS]);
  } finally {
    read.stop();
  }
});

test("a failed read of the scheduler's stays owed and is read once more, and a second failure drops the debt but leaves the query stale", async () => {
  const origin = Date.now();
  const queryClient = newClient();
  const read = servedQuery(queryClient, INBOX, 50, (fetch) =>
    fetch === 2 || fetch === 3 ? Promise.reject(new Error("refused")) : fetch
  );
  let unmount = () => {};
  try {
    await advance(MIN_REFETCH_INTERVAL_MS);
    refreshQueries(queryClient, [{ queryKey: INBOX }]);
    await advance(60);
    const query = queryOf(queryClient, INBOX);
    expect(query.state.status).toBe("error");
    expect(owesRefresh(queryClient, query)).toBe(true);
    await advance(MIN_REFETCH_INTERVAL_MS);
    expect(read.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS, 2 * MIN_REFETCH_INTERVAL_MS]);
    expect(query.state.fetchStatus).toBe("idle");
    expect(owesRefresh(queryClient, query)).toBe(false);
    expect(query.state.isInvalidated).toBe(true);
    await advance(5 * MIN_REFETCH_INTERVAL_MS);
    expect(read.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS, 2 * MIN_REFETCH_INTERVAL_MS]);

    const mountedAt = Date.now() - origin;
    unmount = new QueryObserver(queryClient, { queryKey: INBOX, retry: false }).subscribe(() => {});
    await advance(60);
    expect(read.starts).toEqual([
      0,
      MIN_REFETCH_INTERVAL_MS,
      2 * MIN_REFETCH_INTERVAL_MS,
      mountedAt,
    ]);
    expect(query.state.data).toBe(4);
  } finally {
    unmount();
    read.stop();
  }
});

test("a failed read the scheduler did not send leaves the debt both of the scheduler's reads", async () => {
  const queryClient = newClient();
  const read = servedQuery(queryClient, INBOX, 50, (fetch) =>
    fetch === 2 || fetch === 3 ? Promise.reject(new Error("refused")) : fetch
  );
  try {
    await advance(500);
    refreshQueries(queryClient, [{ queryKey: INBOX }]);
    await advance(20);
    void queryOf(queryClient, INBOX)
      .fetch(undefined, { cancelRefetch: false })
      .catch(() => undefined);
    await advance(4 * MIN_REFETCH_INTERVAL_MS);
    expect(read.starts).toEqual([
      0,
      520,
      520 + MIN_REFETCH_INTERVAL_MS,
      520 + 2 * MIN_REFETCH_INTERVAL_MS,
    ]);
    expect(owesRefresh(queryClient, queryOf(queryClient, INBOX))).toBe(false);
  } finally {
    read.stop();
  }
});

test("a reader's failed read after the scheduler's first failed read leaves the scheduler its one more read", async () => {
  const queryClient = newClient();
  const read = servedQuery(queryClient, INBOX, 50, (fetch) =>
    fetch === 2 || fetch === 3 ? Promise.reject(new Error("refused")) : fetch
  );
  try {
    await advance(MIN_REFETCH_INTERVAL_MS);
    refreshQueries(queryClient, [{ queryKey: INBOX }]);
    await advance(100);
    void queryOf(queryClient, INBOX)
      .fetch(undefined, { cancelRefetch: false })
      .catch(() => undefined);
    await advance(4 * MIN_REFETCH_INTERVAL_MS);
    expect(read.starts).toEqual([
      0,
      MIN_REFETCH_INTERVAL_MS,
      MIN_REFETCH_INTERVAL_MS + 100,
      2 * MIN_REFETCH_INTERVAL_MS + 100,
    ]);
  } finally {
    read.stop();
  }
});

for (const { name, refusal } of [
  { name: "404", refusal: new ApiError(404, { code: "NOT_FOUND", error: "no record" }) },
  { name: "401", refusal: new ApiError(401, { code: "UNAUTHORIZED", error: "signed out" }) },
]) {
  test(`the scheduler's read answered ${name} pays the refresh and is not read again`, async () => {
    const queryClient = newClient();
    const read = servedQuery(queryClient, INBOX, 50, (fetch) =>
      fetch === 1 ? fetch : Promise.reject(refusal)
    );
    try {
      await advance(MIN_REFETCH_INTERVAL_MS);
      refreshQueries(queryClient, [{ queryKey: INBOX }]);
      await advance(60);
      expect(queryOf(queryClient, INBOX).state.error).toBe(refusal);
      expect(owesRefresh(queryClient, queryOf(queryClient, INBOX))).toBe(false);
      await advance(5 * MIN_REFETCH_INTERVAL_MS);
      expect(read.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS]);
      expect(queryOf(queryClient, INBOX).state.isInvalidated).toBe(true);
    } finally {
      read.stop();
    }
  });
}

test("the scheduler's read of a query that retries on its own adds no read once its retries fail", async () => {
  const origin = Date.now();
  const queryClient = newClient();
  const starts: number[] = [];
  const retrying = new QueryObserver(queryClient, {
    queryFn: () => {
      starts.push(Date.now() - origin);
      return starts.length === 1 ? Promise.resolve("answer") : Promise.reject(new Error("refused"));
    },
    queryKey: INBOX,
    retry: 1,
    retryDelay: 100,
    staleTime: 30_000,
  });
  const unsubscribe = retrying.subscribe(() => {});
  try {
    await advance(MIN_REFETCH_INTERVAL_MS);
    refreshQueries(queryClient, [{ queryKey: INBOX }]);
    await advance(200);
    expect(queryOf(queryClient, INBOX).state.status).toBe("error");
    expect(owesRefresh(queryClient, queryOf(queryClient, INBOX))).toBe(false);
    const failedAt = starts.length;
    await advance(5 * MIN_REFETCH_INTERVAL_MS);
    expect(failedAt).toBe(3);
    expect(starts[1]).toBe(MIN_REFETCH_INTERVAL_MS);
    expect(starts).toHaveLength(failedAt);
    expect(queryOf(queryClient, INBOX).state.isInvalidated).toBe(true);
  } finally {
    unsubscribe();
  }
});

function failingInbox(failures: number) {
  const origin = Date.now();
  const starts: number[] = [];
  const options = {
    queryFn: () => {
      starts.push(Date.now() - origin);
      return starts.length === 1 || starts.length > failures + 1
        ? Promise.resolve(starts.length)
        : Promise.reject(new Error("refused"));
    },
    queryKey: INBOX,
    retryDelay: 100,
    staleTime: 30_000,
  };
  return { options, starts };
}

test("a read whose own retries ran gets no more read, though its query's options say no retry as it fails", async () => {
  const queryClient = newClient();
  const { options, starts } = failingInbox(2);
  const observer = new QueryObserver(queryClient, { ...options, retry: 1 });
  const stop = observer.subscribe(() => {});
  try {
    await advance(MIN_REFETCH_INTERVAL_MS);
    refreshQueries(queryClient, [{ queryKey: INBOX }]);
    observer.setOptions({ ...options, retry: false });
    await advance(200);
    const query = queryOf(queryClient, INBOX);
    expect(query.options.retry).toBe(false);
    expect(query.state.fetchFailureCount).toBe(2);
    expect(owesRefresh(queryClient, query)).toBe(false);
    await advance(5 * MIN_REFETCH_INTERVAL_MS);
    expect(starts).toHaveLength(3);
    expect(starts[1]).toBe(MIN_REFETCH_INTERVAL_MS);
  } finally {
    stop();
  }
});

test("a read of a key two observers read with different retries is decided by the tries it made", async () => {
  const queryClient = newClient();
  const { options, starts } = failingInbox(1);
  const retrying = new QueryObserver(queryClient, { ...options, retry: 1 });
  const once = new QueryObserver(queryClient, { ...options, retry: false });
  const stops = [retrying.subscribe(() => {}), once.subscribe(() => {})];
  try {
    await advance(MIN_REFETCH_INTERVAL_MS);
    once.setOptions({ ...options, retry: false });
    refreshQueries(queryClient, [{ queryKey: INBOX }]);
    retrying.setOptions({ ...options, retry: 1 });
    await advance(60);
    const query = queryOf(queryClient, INBOX);
    expect(query.options.retry).toBe(1);
    expect(query.state.fetchFailureCount).toBe(1);
    expect(owesRefresh(queryClient, query)).toBe(true);
    await advance(5 * MIN_REFETCH_INTERVAL_MS);
    expect(starts).toEqual([0, MIN_REFETCH_INTERVAL_MS, 2 * MIN_REFETCH_INTERVAL_MS]);
    expect(owesRefresh(queryClient, query)).toBe(false);
  } finally {
    for (const stop of stops) stop();
  }
});

test("the scheduler's read refused with a 404 of no route is read once more", async () => {
  const refusal = new ApiError(404, {
    code: "NOT_FOUND",
    error: `${NO_ROUTE_MESSAGE_PREFIX} GET /api/v1/inbox`,
  });
  expect(isNoRoute(refusal)).toBe(true);
  const queryClient = newClient();
  const read = servedQuery(queryClient, INBOX, 50, (fetch) =>
    fetch === 2 ? Promise.reject(refusal) : fetch
  );
  try {
    await advance(MIN_REFETCH_INTERVAL_MS);
    refreshQueries(queryClient, [{ queryKey: INBOX }]);
    await advance(60);
    expect(queryOf(queryClient, INBOX).state.error).toBe(refusal);
    expect(owesRefresh(queryClient, queryOf(queryClient, INBOX))).toBe(true);
    await advance(5 * MIN_REFETCH_INTERVAL_MS);
    expect(read.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS, 2 * MIN_REFETCH_INTERVAL_MS]);
    expect(owesRefresh(queryClient, queryOf(queryClient, INBOX))).toBe(false);
  } finally {
    read.stop();
  }
});

test("the scheduler's read refused because no build offers the route yet is not read again, and stays stale", async () => {
  const refusal = notOfferedYetError();
  expect(isNotOfferedYet(refusal)).toBe(true);
  const queryClient = newClient();
  const read = servedQuery(queryClient, INBOX, 50, (fetch) =>
    fetch === 2 ? Promise.reject(refusal) : fetch
  );
  try {
    await advance(MIN_REFETCH_INTERVAL_MS);
    refreshQueries(queryClient, [{ queryKey: INBOX }]);
    await advance(60);
    expect(queryOf(queryClient, INBOX).state.error).toBe(refusal);
    expect(owesRefresh(queryClient, queryOf(queryClient, INBOX))).toBe(false);
    await advance(5 * MIN_REFETCH_INTERVAL_MS);
    expect(read.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS]);
    expect(queryOf(queryClient, INBOX).state.isInvalidated).toBe(true);
  } finally {
    read.stop();
  }
});

test("a failed read an owner asked for is not read again until the owner asks", async () => {
  const origin = Date.now();
  const queryClient = newClient();
  const key: QueryKey = ["issue", "CORE-1", "steps"];
  const starts: number[] = [];
  const unrendered = new QueryObserver(queryClient, {
    enabled: false,
    queryFn: () => {
      starts.push(Date.now() - origin);
      const { promise, reject } = Promise.withResolvers<unknown>();
      setTimeout(() => reject(new Error("refused")), 50);
      return promise;
    },
    queryKey: key,
    retry: false,
  });
  const unsubscribe = unrendered.subscribe(() => {});
  const owner = ownQuery(queryClient, key, () => {});
  try {
    owner.read();
    await advance(5 * MIN_REFETCH_INTERVAL_MS);
    expect(starts).toEqual([0]);
    expect(owesRefresh(queryClient, queryOf(queryClient, key))).toBe(false);
    expect(queryOf(queryClient, key).state.isInvalidated).toBe(true);
    owner.read();
    await advance(60);
    expect(starts).toEqual([0, 5 * MIN_REFETCH_INTERVAL_MS]);
  } finally {
    owner.stop();
    unsubscribe();
  }
});

for (const { name, at, starts } of [
  {
    at: 1_500,
    name: "between the scheduler's two reads",
    starts: [0, 1_000, 2_000, 3_000],
  },
  {
    at: 2_020,
    name: "while the scheduler's second read is out",
    starts: [0, 1_000, 2_000, 3_000, 4_000],
  },
]) {
  test(`an event ${name} of a failing query starts the count of failed reads over`, async () => {
    const queryClient = newClient();
    const read = servedQuery(queryClient, INBOX, 50, (fetch) =>
      fetch === 1 ? fetch : Promise.reject(new Error("refused"))
    );
    try {
      await advance(MIN_REFETCH_INTERVAL_MS);
      refreshQueries(queryClient, [{ queryKey: INBOX }]);
      await advance(at - MIN_REFETCH_INTERVAL_MS);
      refreshQueries(queryClient, [{ queryKey: INBOX }]);
      await advance(6 * MIN_REFETCH_INTERVAL_MS);
      expect(read.starts).toEqual(starts);
      expect(owesRefresh(queryClient, queryOf(queryClient, INBOX))).toBe(false);
    } finally {
      read.stop();
    }
  });
}

test("a next page's read that cancels a full read begun after an event the feed heard leaves the first page owed", async () => {
  const queryClient = newClient();
  const key: QueryKey = ["comments", "CORE-1", "threads", { view: "conversation" }];
  type Page = { readonly before: string | null };
  const origin = Date.now();
  const firstPages: number[] = [];
  const observer = new InfiniteQueryObserver<
    Page,
    Error,
    InfiniteData<Page, string | null>,
    QueryKey,
    string | null
  >(queryClient, {
    getNextPageParam: (page) => page.before ?? undefined,
    initialPageParam: null,
    queryFn: ({ pageParam }) => {
      if (pageParam === null) firstPages.push(Date.now() - origin);
      const { promise, resolve } = Promise.withResolvers<Page>();
      setTimeout(() => resolve({ before: pageParam === null ? "older" : null }), 50);
      return promise;
    },
    queryKey: key,
    retry: false,
    staleTime: Number.POSITIVE_INFINITY,
  });
  const stop = observer.subscribe(() => {});
  try {
    await advance(60);
    hearRefresh(queryClient, [{ queryKey: ["comments", "CORE-1"] }]);
    await advance(20);
    void observer.refetch();
    await advance(10);
    const nextPage = observer.fetchNextPage();
    await advance(70);
    await nextPage;
    refreshQueries(queryClient, [{ queryKey: ["comments", "CORE-1"] }], { heard: true });
    settleHeardRefreshes(queryClient);
    await advance(2_000);
    expect(firstPages).toEqual([0, 80, 80 + MIN_REFETCH_INTERVAL_MS]);
  } finally {
    stop();
    queryClient.clear();
  }
});

test("an answer written in place over one a read begun after an event brought leaves the event's refresh owed", async () => {
  const queryClient = newClient();
  const read = servedQuery(queryClient, INBOX, 50);
  try {
    await advance(60);
    hearRefresh(queryClient, [{ queryKey: INBOX }]);
    await advance(10);
    void queryOf(queryClient, INBOX).fetch(undefined, { cancelRefetch: false });
    await advance(60);
    expect(owesRefresh(queryClient, queryOf(queryClient, INBOX))).toBe(false);
    queryClient.setQueryData(INBOX, "written in place");
    expect(owesRefresh(queryClient, queryOf(queryClient, INBOX))).toBe(true);
    await advance(30);
    refreshQueries(queryClient, [{ queryKey: INBOX }], { heard: true });
    settleHeardRefreshes(queryClient);
    await advance(2_000);
    expect(read.starts).toEqual([0, 70, 70 + MIN_REFETCH_INTERVAL_MS]);
  } finally {
    read.stop();
  }
});

test("whole-cache refresh leaves GitHub answers fresh but refreshes Dispatch answers", async () => {
  const client = newClient();
  const github = (queryKey: QueryKey) => servedQuery(client, queryKey, 10, undefined, GITHUB.meta);
  const queries = [
    github(["github-link", "https://github.com/acme/widgets/pull/7"]),
    github(["github-link-checks", "https://github.com/acme/widgets/pull/7", "abc123"]),
    github(["github", "/repos/acme/widgets/issues/7"]),
    servedQuery(client, ["issues", "project", "CORE"], 10),
  ];
  try {
    await advance(100);
    refreshQueries(client);
    await advance(1_100);
    expect(queries.map((query) => query.starts.length)).toEqual([1, 1, 1, 2]);
    for (const key of ["github-link", "github-link-checks", "github"]) {
      expect(
        client.getQueryCache().find({ exact: false, queryKey: [key] })?.state.isInvalidated
      ).toBe(false);
    }
    refreshQueries(client, [{ queryKey: ["github"] }]);
    await advance(1_100);
    expect(queries[2].starts.length).toBe(2);
  } finally {
    for (const query of queries) query.stop();
    client.clear();
  }
});

const QUESTION_READS: Record<ReferenceSourceKind, "document map" | "source binding"> = {
  artifact: "document map",
  ask: "source binding",
  comment: "source binding",
  message: "source binding",
};

const SOURCE_KINDS = Object.keys(QUESTION_READS) as ReferenceSourceKind[];

function textOf(kind: ReferenceSourceKind, id = `${kind}-1`): TextSource {
  return { document: undefined, id, issue: "CORE-1", kind };
}

const ACCESS_CHANGED = {
  actor: { id: "alice", kind: "user" },
  artifact_id: null,
  created_at: "2026-12-05T00:00:00Z",
  id: 1,
  issue_key: null,
  notify: false,
  payload: { change: "visibility", project: "CORE" },
  project: "CORE",
  seq: 1,
  type: "project.access_changed",
} as unknown as DispatchEvent;

test("the whole-cache refresh reads every document's map and no source's binding, which an access change still reads", async () => {
  const client = newClient();
  const served = SOURCE_KINDS.map((kind) => {
    const options = questionsQuery(textOf(kind));
    return { kind, query: servedQuery(client, options.queryKey, 10, undefined, options.meta) };
  });
  try {
    await advance(100);
    refreshQueries(client);
    await advance(MIN_REFETCH_INTERVAL_MS + 100);
    for (const { kind, query } of served) {
      const { queryKey } = questionsQuery(textOf(kind));
      const read = QUESTION_READS[kind];
      expect(query.starts.length, `${kind}: ${read}`).toBe(read === "document map" ? 2 : 1);
      expect(client.getQueryState(queryKey)?.isInvalidated, `${kind}: ${read}`).toBe(false);
    }

    refreshQueries(client, questionMapTargets(ACCESS_CHANGED));
    await advance(MIN_REFETCH_INTERVAL_MS + 100);
    for (const { kind, query } of served) {
      expect(query.starts.length, `${kind}: ${QUESTION_READS[kind]}`).toBe(
        QUESTION_READS[kind] === "document map" ? 3 : 2
      );
    }
  } finally {
    for (const { query } of served) query.stop();
    client.clear();
  }
});

test("the whole-cache refresh passes an inactive or failed binding by, and reads a document map that was in flight once more", async () => {
  const client = newClient();
  const inactive = questionsQuery(textOf("comment", "comment-inactive"));
  const unmounted = new QueryObserver(client, {
    meta: inactive.meta,
    queryFn: async () => ({ document: "doc-1", questions: [] }),
    queryKey: inactive.queryKey,
  });
  const failed = questionsQuery(textOf("message", "message-404"));
  let failedFetches = 0;
  const failing = new QueryObserver(client, {
    meta: failed.meta,
    queryFn: async () => {
      failedFetches += 1;
      throw new ApiError(404, { code: "NOT_FOUND", error: "the text belongs to no document" });
    },
    queryKey: failed.queryKey,
    retry: false,
  });
  const document = questionsQuery(textOf("artifact", "doc-slow"));
  try {
    unmounted.subscribe(() => {})();
    const stopFailing = failing.subscribe(() => {});
    await advance(100);
    expect(client.getQueryState(failed.queryKey)?.status).toBe("error");
    const slow = servedQuery(client, document.queryKey, 500, undefined, document.meta);
    try {
      await advance(100);
      refreshQueries(client);
      await advance(2_000);
      expect(slow.starts.length, "the document map is read again after its read settles").toBe(2);
      expect(slow.starts[1]).toBeGreaterThanOrEqual(500);
      expect(slow.mostInFlight()).toBe(1);
      expect(client.getQueryState(inactive.queryKey)?.isInvalidated).toBe(false);
      expect(failedFetches).toBe(1);

      refreshQueries(client, questionMapTargets(ACCESS_CHANGED));
      await advance(MIN_REFETCH_INTERVAL_MS + 100);
      expect(client.getQueryState(inactive.queryKey)?.isInvalidated).toBe(true);
      expect(failedFetches).toBe(2);
    } finally {
      slow.stop();
      stopFailing();
    }
  } finally {
    client.clear();
  }
});

function under(queryClient: QueryClient): (props: { children: ReactNode }) => ReactNode {
  return ({ children }) => createElement(QueryClientProvider, { client: queryClient }, children);
}

function askedQueries(
  queryClient: QueryClient,
  names: readonly string[],
  asked: string[]
): () => void {
  const stops = names.map((name) =>
    new QueryObserver(queryClient, {
      queryFn: () => {
        asked.push(name);
        return name;
      },
      queryKey: ["issue", name],
      retry: false,
      staleTime: 30_000,
    }).subscribe(() => {})
  );
  return () => {
    for (const stop of stops) stop();
  };
}

test("the whole-cache refresh reads first the query a component reports on screen, made after 200 others", async () => {
  const queryClient = newClient();
  const asked: string[] = [];
  const offScreen = Array.from({ length: 200 }, (_, index) => `CORE-${index + 1}`);
  const stop = askedQueries(queryClient, [...offScreen, "CORE-seen"], asked);
  const card = renderHook(() => useQueriesOnScreen([["issue", "CORE-seen"]]), {
    wrapper: under(queryClient),
  });
  try {
    await advance(2_000);
    expect(asked.splice(0)).toEqual([...offScreen, "CORE-seen"]);

    refreshQueries(queryClient);
    await settle();

    expect(asked).toEqual(["CORE-seen", ...offScreen]);
  } finally {
    card.unmount();
    stop();
  }
});

for (const left of ["off screen", "unmounted"] as const) {
  test(`the whole-cache refresh reads a query in the order it was made again once its component is ${left}`, async () => {
    const screen = installIntersectionObserver();
    const queryClient = newClient();
    const asked: string[] = [];
    const before = ["CORE-1", "CORE-2", "CORE-3"];
    const stop = askedQueries(queryClient, [...before, "CORE-seen"], asked);
    const card = renderHook(() => useQueriesOnScreen([["issue", "CORE-seen"]]), {
      wrapper: under(queryClient),
    });
    const element = document.createElement("div");
    const unwatch = card.result.current[1](element);
    let mounted = true;
    try {
      await advance(2_000);
      asked.splice(0);
      refreshQueries(queryClient);
      await settle();
      expect(asked.splice(0)).toEqual(["CORE-seen", ...before]);

      await advance(2_000);
      if (left === "off screen") {
        act(() => screen.hide(element));
      } else {
        card.unmount();
        mounted = false;
      }
      refreshQueries(queryClient);
      await settle();

      expect(asked).toEqual([...before, "CORE-seen"]);
    } finally {
      unwatch?.();
      if (mounted) card.unmount();
      stop();
      screen.restore();
    }
  });
}

test("a read of a fetch order starts no clock, and the clock's start dates a fetch already out before every later fetch", async () => {
  const queryClient = new QueryClient();
  const none = { answered: 0, refused: 0, started: 0 };
  const reads = [servedQuery(queryClient, ["inbox"], 100)];
  try {
    expect(fetchOrder(queryClient, ["inbox"])).toEqual(none);
    reads.push(servedQuery(queryClient, ["issue", "CORE-1"], 10));
    await advance(20);
    expect(queryOf(queryClient, ["issue", "CORE-1"]).state.status).toBe("success");
    expect(fetchOrder(queryClient, ["issue", "CORE-1"])).toEqual(none);

    trackQueryFetches(queryClient);
    const out = fetchOrder(queryClient, ["inbox"]).started;
    expect(out).toBeGreaterThan(0);
    reads.push(servedQuery(queryClient, ["projects"], 10));
    expect(fetchOrder(queryClient, ["projects"]).started).toBeGreaterThan(out);
    await advance(100);
    expect(fetchOrder(queryClient, ["inbox"])).toEqual({ answered: out, refused: 0, started: out });
  } finally {
    for (const read of reads) read.stop();
  }
});
