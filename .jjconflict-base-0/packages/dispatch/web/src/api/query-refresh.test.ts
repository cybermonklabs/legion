import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts/dispatch-api-constants";
import {
  focusManager,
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
import { useQueriesOnScreen } from "../features/shell/useQueriesOnScreen";
import { ApiError, isNoRoute, isNotOfferedYet, notOfferedYetError } from "./client";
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

// The scheduler runs on the clock: every test drives fake timers, and each answer from the server
// is a timer too, so a fetch takes exactly as long as the test says.
beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(() => {
  jest.useRealTimers();
});

/** Lets every promise chain that a timer released run to its end. */
async function settle(): Promise<void> {
  for (let index = 0; index < 20; index += 1) {
    await Promise.resolve();
  }
}

/** Moves the clock in 10 ms steps, settling the promises each step releases. */
async function advance(ms: number): Promise<void> {
  for (let elapsed = 0; elapsed < ms; elapsed += 10) {
    jest.advanceTimersByTime(Math.min(10, ms - elapsed));
    await settle();
  }
}

interface ServedQuery {
  /** When each fetch began, in ms since the test's start. */
  readonly starts: number[];
  /** The most requests for this query ever in flight at once. */
  readonly mostInFlight: () => number;
  readonly stop: () => void;
}

/**
 * A rendered query whose every fetch answers `respond(n)` after `latencyMs`. `n` counts fetches
 * from 1.
 */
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
    // Three seconds of events cost a few fetches, not thirty.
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
    // The first fetch is out from 0 to 400 ms; an event arrives at 100, 200 and 300 ms.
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

// The Conversation appends older pages as each read settles. Such an append cannot answer an
// event about a new root above its cursor: the first page still owes that event's refresh.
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

// A refresh that arrives during a fetch is owed unless the fetch settles with a search timeout. A
// search still busy at the scheduler's read is read once more, and no more: this one retries
// nothing of its own (`retry: false`), where the app's search keeps its own retries
// (`SearchPalette.test.tsx`).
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
      // The search is out from 0 to 400 ms; the refresh arrives at 100 ms.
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

// A marked result does not suppress refresh during a later fetch or after a later failure.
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

    // It settles at 1,500 ms; the next fetch starts on the following tick, not at the 1 s mark.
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

/** Hides the page as a browser does: `visibilityState` reads `hidden`, and `visibilitychange`
 *  fires on the document, bubbling to the window, where TanStack's `focusManager` listens. */
function hideTab(): void {
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
}

/** Shows the page again: the override goes, and `visibilitychange` fires once more. */
function showTab(): void {
  Reflect.deleteProperty(document, "visibilityState");
  document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
}

// The client is never mounted, so TanStack's own refetch on focus does not run here: a fetch on
// show is the scheduler's.
test("a hidden tab starts no read for an event", async () => {
  const queryClient = newClient();
  const detail = servedQuery(queryClient, ["issue", "CORE-1"], 50);
  try {
    await advance(2_000);
    hideTab();
    refreshQueries(queryClient, [{ queryKey: ["issue", "CORE-1"] }]);
    await advance(MIN_REFETCH_INTERVAL_MS + 500);

    expect(detail.starts).toEqual([0]);
  } finally {
    detail.stop();
    showTab();
  }
});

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

// The client is never mounted, so the scheduler's hold is `focusManager`'s one listener here.
test("a hidden tab holds no subscription to its visibility once it owes no read", async () => {
  const queryClient = newClient();
  const detail = servedQuery(queryClient, ["issue", "CORE-1"], 50);
  try {
    await advance(2_000);
    hideTab();
    refreshQueries(queryClient, [{ queryKey: ["issue", "CORE-1"] }]);
    await advance(MIN_REFETCH_INTERVAL_MS + 500);
    expect(focusManager.hasListeners()).toBe(true);

    queryClient.removeQueries({ queryKey: ["issue", "CORE-1"] });

    expect(focusManager.hasListeners()).toBe(false);
  } finally {
    detail.stop();
    showTab();
  }
});

test("a read nothing renders is only marked stale", async () => {
  const queryClient = newClient();
  let fetched = 0;
  // Once rendered and since unmounted, and never rendered at all.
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
  // Two Inbox reads on their first load: one lands holding a row of CORE-1's, one does not.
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

    // Neither first load is cancelled; only the one whose body holds the issue is fetched again.
    expect(holds.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS]);
    expect(lacks.starts).toEqual([0]);
  } finally {
    holds.stop();
    lacks.stop();
  }
});

test("a refresh judges every check before it marks any query, and gives each check the client", () => {
  const queryClient = newClient();
  const keyA = ["issue-summary", "CORE-1"];
  const keyB = ["issue-summary", "CORE-2"];
  queryClient.setQueryData(keyA, { title: "First issue" });
  queryClient.setQueryData(keyB, { title: "Second issue" });
  let checkClient: QueryClient | undefined;
  try {
    refreshQueries(queryClient, [
      { queryKey: keyA },
      {
        queryKey: keyB,
        when: (_data, _query, receivedClient) => {
          checkClient = receivedClient;
          return queryClient.getQueryState(keyA)?.isInvalidated !== true;
        },
      },
    ]);

    expect(queryClient.getQueryState(keyB)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(keyA)?.isInvalidated).toBe(true);
    expect(checkClient).toBe(queryClient);
  } finally {
    queryClient.clear();
  }
});

test("a refresh owed to a removed read is not paid by the read that replaces it", async () => {
  const queryClient = newClient();
  const first = servedQuery(queryClient, ["issues", "pinned"], 500);
  await advance(100);
  refreshQueries(queryClient, [{ queryKey: ["issues", "pinned"] }]);
  first.stop();
  queryClient.removeQueries({ queryKey: ["issues", "pinned"] });
  await advance(100);

  const second = servedQuery(queryClient, ["issues", "pinned"], 100);
  try {
    await advance(3_000);
    expect(second.starts).toEqual([0]);
  } finally {
    second.stop();
  }
});

test("a read left inside the second after a fetch an event landed in still owes that event when it is rendered again", async () => {
  const queryClient = newClient();
  const key = ["issue-summary", "CORE-1"];
  const summary = servedQuery(queryClient, key, 300);
  await advance(1_200);
  // A first event fetches at 1,200 ms; a second lands at 1,300 ms while that fetch is out, whose
  // body was composed before it. The fetch settles at 1,500 ms and the owed one waits for 2,200.
  refreshQueries(queryClient, [{ exact: true, queryKey: key }]);
  await advance(100);
  refreshQueries(queryClient, [{ exact: true, queryKey: key }]);
  await advance(250);
  // The page is left inside that wait.
  summary.stop();
  await advance(2_000);

  expect(summary.starts).toEqual([0, 1_200]);
  // Nothing fetched the answer composed after the second event, so the read must still be stale,
  // or the page that renders it again shows the answer from before it.
  expect(queryClient.getQueryState(key)?.isInvalidated).toBe(true);
});

test("a test of a read's data while a fetch is out runs on the response that lands, not the data it replaces", async () => {
  const queryClient = newClient();
  // The second fetch's body, composed before the test below, holds a row of CORE-1's; the data
  // on screen when the test runs does not.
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

// An owner that reads on its own terms hears every refresh that reaches its query: one already
// marked stale - a read that failed leaves it so - takes the mark again with no change of state
// to see, and must still be heard, and so must a refresh of the whole cache (the feed's, after a
// gap), which names no target. A refresh of another query, and one after the owner stops holding
// it, is not heard.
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

/** The keys of the reads `queryClient` holds that owe a refresh, in the cache's order. */
function owing(queryClient: QueryClient): QueryKey[] {
  return queryClient
    .getQueryCache()
    .getAll()
    .filter((query) => owesRefresh(queryClient, query))
    .map((query) => query.queryKey);
}

// A replay hands the feed many events at once, and the batch's refresh walks the cache for them
// all, so an arrival walks none of it: each read's debt is read from the targets heard. A target
// with a test of the data is the flush's to judge, so it owes nothing yet.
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

// An arrival dates the debt of the reads the cache holds as it comes. A read the cache takes after
// it was not there for it, and is owed from the batch's refresh, or from a later arrival.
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

// The debts an arrival records mark nothing on the reads, so the cache tells no reader of them:
// the scheduler tells the reader of a read as an arrival records one on it and as the batch hands
// it over.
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

/** The one query `queryKey` names exactly. */
function queryOf(queryClient: QueryClient, queryKey: QueryKey) {
  const query = queryClient.getQueryCache().find({ exact: true, queryKey });
  if (query === undefined) throw new Error(`no query ${JSON.stringify(queryKey)}`);
  return query;
}

// An answer is as old as the read that brought it: one whose read began before the feed heard an
// event was composed before that event, whenever it lands, and the batch's refresh still sends the
// read after it, a second after the read before.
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

// A read begun after the feed heard an event reads what was committed after it: its answer settles
// that event's debt as it lands, so the batch's refresh then marks it stale for nothing and sends
// no read of it.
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

// So does a read begun after the scheduler took the debt over, while the second since the read
// before holds the scheduler's own: the debt is paid as its answer lands, not when that second ends.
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

/** An event the feed heard at 60 ms and a read of the Inbox begun at 80 ms, which lands at 130 ms
 *  with what it read; `meanwhile` runs at 100 ms, and `refresh` at 160 ms. */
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

// A read begun between two events can answer only the first. The second can reach the query by a
// target with a test of its data, or be one the feed takes only at its batch - the whole cache
// after a gap - or come from a caller of the scheduler apart from the feed: each still owes a read
// begun after it, which the interval holds to a second after the read before.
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

// A read begun after the feed heard an event pays its refresh only with an answer: one that fails,
// or that a cancel takes back, still out at the batch's refresh, reads nothing that came after
// the event, which is then read again.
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

// The scheduler's own read pays the refresh it was sent for as its answer lands, as any read does,
// and not as it is sent. While it is out, the debt alone says the answer held is older than the
// event: a read begun before a later event clears the stale mark as it lands.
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

// A failed read of the scheduler's pays nothing, so it is read once more a second after it. A
// second failure for the same debt drops the debt rather than reading on every second, and the
// failed read leaves the query marked stale, so the next mount, focus or reader still reads it.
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

// Only the scheduler's own reads count toward the two: a reader's read begun after the event that
// fails pays nothing and takes none of them.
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

// The same where the reader's read fails after the scheduler's first: it takes the place of
// neither, so the scheduler still sends its one more read, a second after the reader's began.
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

// An answer the app treats as final pays the refresh as an answer does: a 404 says the record does
// not exist, which only the event that creates it changes (`answeredNotFound`), and a 401, as each
// outcome no read retries (`isRetryableQueryError`), answers the same again at once. The
// scheduler reads neither again, and the failed fetch leaves the query marked stale.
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

// A query whose `retry` asks again after a failure has a failure rule of its own, the app's
// (`queryRetry`) among them: once its retries fail, the scheduler adds no read to them, and the
// failed fetch leaves the query marked stale.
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
    // The first load, the scheduler's read at the second and its one retry, and nothing after.
    expect(failedAt).toBe(3);
    expect(starts[1]).toBe(MIN_REFETCH_INTERVAL_MS);
    expect(starts).toHaveLength(failedAt);
    expect(queryOf(queryClient, INBOX).state.isInvalidated).toBe(true);
  } finally {
    unsubscribe();
  }
});

/** The options of a rendered read of the Inbox whose fetches after its first fail `failures`
 *  times, each the moment it is asked, with 100 ms between a try and its retry, and `starts`, when
 *  each fetch began. Every observer of the read takes these, whatever `retry` it adds. */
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

// What decides is what the failed read did, not the options its query holds as it fails: each
// render pushes an observer's options onto its query, and TanStack's retryer keeps the `retry`
// the read began with. A read whose own retries ran adds no read, though the options say
// `retry: false` by the time it fails.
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
    // The first load, the scheduler's read at the second and its one retry, and nothing after.
    expect(starts).toHaveLength(3);
    expect(starts[1]).toBe(MIN_REFETCH_INTERVAL_MS);
  } finally {
    stop();
  }
});

// Two observers of one key can ask for different retries: the query takes the options of
// whichever rendered last. A read that made one try, begun under the options that retry nothing,
// gets its one more read though the other observer's `retry` lands on the query before it fails.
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

// A 404 is the record's answer only where a route that reads it gave it. A build that serves no
// such route, as an older one does while a release rolls out (`isNoRoute`), said nothing of the
// record, and the one more read may reach a build that does.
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

// The client refuses a read no build that answered offers yet once its own tries of it are spent
// (`isNotOfferedYet`). That says nothing of the record either, but the scheduler reads it no more:
// while the release rolls out, a read again reaches an older build as likely as not, as the
// client's own rule and the page reads' (`pageRetry`) say. The debt drops, and the failed fetch
// leaves the query marked stale for its next reader.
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

// An owner reads the query it holds, which nothing renders, on its own terms (`ownQuery`): the
// Steps tab asks again at its catch-up's next read. A read of the owner's that fails is read again
// by no one else, and leaves the query marked stale, so the owner's next read reads it.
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

// A newer event raises the debt, which a read begun before it cannot pay: whichever failed read it
// follows, it is owed two reads of the scheduler's begun after it.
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

// A next page's read refreshes none of the pages a query holds, even where it cancels a read of
// them begun after the event: the first page still owes the event's refresh.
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

// An answer written in place came from no read, so it pays no event's refresh, even over an answer
// a read begun after the event brought.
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
    // An explicit refresh still reaches a GitHub query: only the event feed's catch-all skips it.
    refreshQueries(client, [{ queryKey: ["github"] }]);
    await advance(1_100);
    expect(queries[2].starts.length).toBe(2);
  } finally {
    for (const query of queries) query.stop();
    client.clear();
  }
});

/** What draws a hook under `queryClient`. */
function under(queryClient: QueryClient): (props: { children: ReactNode }) => ReactNode {
  return ({ children }) => createElement(QueryClientProvider, { client: queryClient }, children);
}

/** A rendered query under `["issue", name]` for each of `names`, made in that order, each of whose
 *  fetches puts its name on `asked` and answers at once. */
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

// A refresh's reads may be sent a few at a time, in the order it owes them, so the queries a
// component reports on screen come first, however many the page made before them, and the rest
// keep the order they were made in.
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

// A query whose component no longer stands on screen, or no longer reports it at all, is read
// again in the order it was made.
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

// A render reads the order of a query's fetches, so the read writes nothing: on a client whose
// clock has not started, it dates no fetch, and no fetch begun after it is dated either. The
// clock's start dates the fetch already out, before every fetch begun after it.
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
