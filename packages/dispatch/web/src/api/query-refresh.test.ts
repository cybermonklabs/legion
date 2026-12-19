import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import {
  focusManager,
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
import { ApiError } from "./client";
import { GITHUB } from "./queries";
import { replaceQueryData } from "./query-client";
import {
  MIN_REFETCH_INTERVAL_MS,
  ownQuery,
  refreshQueries,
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

// A refresh that arrives during a fetch is owed unless the fetch settles with a search timeout.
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
    DATABASE_BUSY: [0, MIN_REFETCH_INTERVAL_MS],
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
  const pinned = servedQuery(queryClient, ["issues", "pinned"], 1_500);
  try {
    await advance(100);
    refreshQueries(queryClient, [{ queryKey: ["issues", "pinned"] }]);
    await advance(4_000);

    // It settles at 1,500 ms; the next fetch starts on the following tick, not at the 1 s mark.
    expect(pinned.starts).toHaveLength(2);
    expect(pinned.starts[1]).toBeGreaterThanOrEqual(1_500);
    expect(pinned.starts[1]).toBeLessThan(1_510);
    expect(pinned.mostInFlight()).toBe(1);
  } finally {
    pinned.stop();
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
  // Two issues' ask lists on their first load: one lands holding a row of CORE-1's, one does not.
  const holds = servedQuery(queryClient, ["asks", "CORE-1"], 300, () => [{ issue_key: "CORE-1" }]);
  const lacks = servedQuery(queryClient, ["asks", "OTHER-1"], 300, () => [
    { issue_key: "OTHER-1" },
  ]);
  try {
    await advance(100);
    refreshQueries(queryClient, [
      {
        queryKey: ["asks"],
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
  const pinned = servedQuery(queryClient, ["issues", "pinned"], 400, (fetch) =>
    fetch === 2 ? [{ key: "OTHER-1" }, { key: "CORE-1" }] : [{ key: "OTHER-1" }]
  );
  try {
    await advance(1_500);
    refreshQueries(queryClient, [{ queryKey: ["issues", "pinned"] }]);
    await advance(100);
    refreshQueries(queryClient, [
      {
        queryKey: ["issues", "pinned"],
        when: (data) =>
          Array.isArray(data) && data.some((row: { key: string }) => row.key === "CORE-1"),
      },
    ]);
    await advance(3_000);

    expect(pinned.starts).toEqual([0, 1_500, 2_500]);
    expect(pinned.mostInFlight()).toBe(1);
  } finally {
    pinned.stop();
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

// Every fetch the scheduler starts says what it is for in TanStack's fetch metadata, which
// `DispatchQueryClient` reads for the read's purpose: a background read, and where it comes from -
// an event's targets, or an owner's read (`targeted`), or the whole-cache refresh after an
// incomplete replay (`recovery`), which a correction must not wait behind. A query that owes both
// when its fetch starts is `targeted`, whichever was asked first; one whose targeted debt a fetch
// already paid owes only the recovery.
test("the scheduler fetches as a background read, targeted for targets, recovery for the whole cache, and targeted for a query owed both", async () => {
  const queryClient = newClient();
  const metas = new Map<string, unknown[]>();
  const observers = ["CORE-1", "CORE-2", "CORE-3", "CORE-4"].map((key) => {
    const queryKey = ["issue", key];
    metas.set(key, []);
    return new QueryObserver(queryClient, {
      queryFn: () => {
        metas
          .get(key)
          ?.push(queryClient.getQueryCache().find({ exact: true, queryKey })?.state.fetchMeta);
        const { promise, resolve } = Promise.withResolvers<string>();
        setTimeout(() => resolve(key), 50);
        return promise;
      },
      queryKey,
      retry: false,
      staleTime: 30_000,
    }).subscribe(() => {});
  });
  const target = (key: string) => ({ exact: true, queryKey: ["issue", key] });
  try {
    await advance(2_000);
    // Three reads go out for their targets; while they are out, CORE-3 owes its target again,
    // then every query owes the whole cache's refresh, then CORE-1 owes its target again.
    refreshQueries(queryClient, [target("CORE-1"), target("CORE-2"), target("CORE-3")]);
    refreshQueries(queryClient, [target("CORE-3")]);
    refreshQueries(queryClient);
    refreshQueries(queryClient, [target("CORE-1")]);
    await advance(3_000);

    const targeted = { origin: "targeted", read: "background" };
    const recovery = { origin: "recovery", read: "background" };
    expect(Object.fromEntries(metas)).toEqual({
      "CORE-1": [null, targeted, targeted],
      "CORE-2": [null, targeted, recovery],
      "CORE-3": [null, targeted, targeted],
      "CORE-4": [null, recovery],
    });
  } finally {
    for (const unsubscribe of observers) unsubscribe();
    queryClient.clear();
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

test("a cancelled refresh re-reads once after the interval, while a terminal error or removed query does not", async () => {
  const cancelledClient = newClient();
  const cancelled = servedQuery(cancelledClient, ["issue", "CORE-1"], 400);
  try {
    await advance(2_000);
    await turnsUntil(
      "the initial issue read to settle",
      () => cancelledClient.getQueryState(["issue", "CORE-1"])?.fetchStatus === "idle"
    );
    refreshQueries(cancelledClient, [{ exact: true, queryKey: ["issue", "CORE-1"] }]);
    await turnsUntil("the refresh to start", () => cancelled.starts.length === 2);
    await advance(100);
    await cancelledClient.cancelQueries({ exact: true, queryKey: ["issue", "CORE-1"] });
    await advance(900);
    await turnsUntil("the cancelled refresh to re-read", () => cancelled.starts.length === 3, {
      state: () => JSON.stringify(cancelled.starts),
    });
    await advance(400);
    await turnsUntil(
      "the cancelled refresh's replacement to settle",
      () => cancelledClient.getQueryState(["issue", "CORE-1"])?.fetchStatus === "idle"
    );
    await advance(1_700);
    expect(cancelled.starts).toEqual([0, 2_000, 3_000]);
    expect(cancelledClient.getQueryState(["issue", "CORE-1"])?.isInvalidated).toBe(false);
  } finally {
    cancelled.stop();
    cancelledClient.clear();
  }

  const failedClient = newClient();
  const failed = servedQuery(failedClient, ["issue", "CORE-2"], 400, (fetch) =>
    fetch === 2 ? Promise.reject(new ApiError(500, { code: "INTERNAL", error: "boom" })) : fetch
  );
  try {
    await advance(2_000);
    await turnsUntil(
      "the initial issue read to settle",
      () => failedClient.getQueryState(["issue", "CORE-2"])?.fetchStatus === "idle"
    );
    refreshQueries(failedClient, [{ exact: true, queryKey: ["issue", "CORE-2"] }]);
    await turnsUntil("the refresh to start", () => failed.starts.length === 2);
    await advance(400);
    await turnsUntil(
      "the refresh to end with a terminal error",
      () => failedClient.getQueryState(["issue", "CORE-2"])?.status === "error"
    );
    await advance(2_600);
    expect(failed.starts).toEqual([0, 2_000]);
  } finally {
    failed.stop();
    failedClient.clear();
  }

  const removedClient = newClient();
  const removed = servedQuery(removedClient, ["issue", "CORE-3"], 400);
  try {
    await advance(2_000);
    await turnsUntil(
      "the initial issue read to settle",
      () => removedClient.getQueryState(["issue", "CORE-3"])?.fetchStatus === "idle"
    );
    refreshQueries(removedClient, [{ exact: true, queryKey: ["issue", "CORE-3"] }]);
    await turnsUntil("the refresh to start before removal", () => removed.starts.length === 2);
    await advance(100);
    removed.stop();
    removedClient.removeQueries({ exact: true, queryKey: ["issue", "CORE-3"] });
    await advance(3_000);
    expect(removed.starts).toEqual([0, 2_000]);
  } finally {
    removed.stop();
    removedClient.clear();
  }
});

test("a foreign fetch started after a refresh is owed that cancels before answering leaves the refresh owed", async () => {
  const queryClient = newClient();
  const queryKey = ["issue", "CORE-1"];
  const issue = servedQuery(queryClient, queryKey, 400);
  try {
    await advance(100);
    refreshQueries(queryClient, [{ exact: true, queryKey }]);
    await advance(300);
    await turnsUntil(
      "the issue's first read to settle",
      () => queryClient.getQueryState(queryKey)?.fetchStatus === "idle"
    );
    await advance(100);
    // Bypass the scheduler: this fetch starts after the event, but never answers it.
    void queryClient
      .getQueryCache()
      .find({ exact: true, queryKey })
      ?.fetch()
      .catch(() => undefined);
    await turnsUntil("the foreign issue fetch to start", () => issue.starts.length === 2);
    await advance(100);
    await queryClient.cancelQueries({ exact: true, queryKey });
    await advance(900);
    await turnsUntil(
      "the refresh owed after the cancelled foreign fetch to start",
      () => issue.starts.length === 3,
      { state: () => JSON.stringify(issue.starts) }
    );
    await advance(400);
    await turnsUntil(
      "the refresh owed after the cancelled foreign fetch to settle",
      () => queryClient.getQueryState(queryKey)?.fetchStatus === "idle"
    );
    await advance(1_700);
    expect(issue.starts).toEqual([0, 500, 1_500]);
    expect(queryClient.getQueryState(queryKey)?.isInvalidated).toBe(false);
  } finally {
    issue.stop();
    queryClient.clear();
  }
});

// A whole-query fetch that replaces the scheduler's own, cancelling it, answers the refresh that
// fetch was covering: all of its answer is composed after the event, so the query is read once
// more and not twice. A replacement that starts in the same millisecond as the fetch it replaced
// is that same case: the cancelled fetch's start says nothing about the order of the debt and the
// answer.
// An event that reaches the query once the replacement has begun composing - its query function
// has run - is a debt of its own that the replacement cannot pay: the query is read once more, a
// second after the replacement began, and ends on that later answer. So the read that does not
// happen above is asserted beside the read the scheduler still owes here.
// The other composition boundary - a read handed to another query's fetch (`readingAs`), which
// begins composing before its child's request goes to transport - is covered by "delegating a
// background fetch begins composition before its child's transport starts" in
// `query-client.test.ts`.
test.each([
  { name: "with different fetch start times", replacementDelayMs: 100 },
  { name: "with fetches in the same millisecond", replacementDelayMs: 0 },
])(
  "a whole-query replacement answers the refresh it replaced, and a refresh asked once it composes is read after it $name",
  async ({ replacementDelayMs }) => {
    const queryClient = newClient();
    const queryKey = ["issue", "CORE-1"];
    const issue = servedQuery(queryClient, queryKey, 400);
    try {
      await advance(500);
      await turnsUntil(
        "the initial held issue read to settle",
        () => queryClient.getQueryState(queryKey)?.fetchStatus === "idle"
      );
      expect(queryClient.getQueryData<number>(queryKey)).toBe(1);

      refreshQueries(queryClient, [{ exact: true, queryKey }]);
      await advance(MIN_REFETCH_INTERVAL_MS - 500);
      await turnsUntil("the scheduler's issue refresh to start", () => issue.starts.length === 2);
      expect(issue.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS]);
      await advance(replacementDelayMs);

      const query = queryClient.getQueryCache().find({ exact: true, queryKey });
      if (query === undefined) throw new Error("the held issue query is missing");
      const schedulerRequest = query.promise;
      expect(schedulerRequest).toBeDefined();

      let replacementResult: { value: unknown } | { error: unknown } | undefined;
      // Replace the whole query synchronously; no page read or newer event owes another refresh.
      void query.fetch(undefined, { cancelRefetch: true }).then(
        (value) => {
          replacementResult = { value };
        },
        (error) => {
          replacementResult = { error };
        }
      );
      expect(query.promise).toBeDefined();
      expect(query.promise).not.toBe(schedulerRequest);
      await settle();
      const replacedAt = MIN_REFETCH_INTERVAL_MS + replacementDelayMs;
      const expectedStarts = [0, MIN_REFETCH_INTERVAL_MS, replacedAt];
      expect(issue.starts).toEqual(expectedStarts);

      await advance(400);
      await turnsUntil(
        "the whole-query replacement to answer the original refresh",
        () => replacementResult !== undefined
      );
      expect(replacementResult).toEqual({ value: 3 });
      await settle();
      await advance(2 * MIN_REFETCH_INTERVAL_MS);

      expect(issue.starts).toEqual(expectedStarts);
      expect(queryClient.getQueryData<number>(queryKey)).toBe(3);

      // A second cycle, where the replacement cannot pay every debt. This event is read at once,
      // and the event during that read is owed a read begun after it, which waits out the second
      // since the read it came during began.
      const secondEventAt = replacedAt + 400 + 2 * MIN_REFETCH_INTERVAL_MS;
      refreshQueries(queryClient, [{ exact: true, queryKey }]);
      await turnsUntil("the issue's next read to start", () => issue.starts.length === 4, {
        state: () => JSON.stringify(issue.starts),
      });
      await advance(100);
      refreshQueries(queryClient, [{ exact: true, queryKey }]);
      await advance(MIN_REFETCH_INTERVAL_MS - 100);
      await turnsUntil("the refresh owed that read to start", () => issue.starts.length === 5, {
        state: () => JSON.stringify(issue.starts),
      });
      await advance(replacementDelayMs);

      let laterResult: { value: unknown } | { error: unknown } | undefined;
      void query.fetch(undefined, { cancelRefetch: true }).then(
        (value) => {
          laterResult = { value };
        },
        (error) => {
          laterResult = { error };
        }
      );
      await turnsUntil(
        "the later whole-query replacement to start",
        () => issue.starts.length === 6,
        { state: () => JSON.stringify(issue.starts) }
      );
      // The replacement's query function has run, so it composes its answer from here: this event
      // is a debt it cannot pay, though the clock reads the millisecond of its start.
      refreshQueries(queryClient, [{ exact: true, queryKey }]);
      const replacedAgainAt = secondEventAt + MIN_REFETCH_INTERVAL_MS + replacementDelayMs;
      const laterStarts = [
        ...expectedStarts,
        secondEventAt,
        secondEventAt + MIN_REFETCH_INTERVAL_MS,
        replacedAgainAt,
      ];

      await advance(400);
      await turnsUntil(
        "the later whole-query replacement to answer the refresh it replaced",
        () => laterResult !== undefined
      );
      expect(laterResult).toEqual({ value: 6 });
      expect(issue.starts).toEqual(laterStarts);
      expect(queryClient.getQueryData<number>(queryKey)).toBe(6);
      // The event that came while it composed is still owed.
      expect(queryClient.getQueryState(queryKey)?.isInvalidated).toBe(true);

      await advance(2 * MIN_REFETCH_INTERVAL_MS);
      expect(issue.starts).toEqual([...laterStarts, replacedAgainAt + MIN_REFETCH_INTERVAL_MS]);
      expect(queryClient.getQueryData<number>(queryKey)).toBe(7);
      expect(queryClient.getQueryState(queryKey)?.isInvalidated).toBe(false);
    } finally {
      issue.stop();
      queryClient.clear();
    }
  }
);
