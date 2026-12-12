import { afterEach, beforeEach, expect, jest, test } from "bun:test";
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
import { questionsQuery } from "../features/refs/reference-target";
import type { TextSource } from "../features/refs/text-references";
import { useQueriesOnScreen } from "../features/shell/useQueriesOnScreen";
import { ApiError, type ReferenceSourceKind } from "./client";
import { questionMapTargets } from "./event-refresh";
import { GITHUB } from "./queries";
import { replaceQueryData } from "./query-client";
import {
  MIN_REFETCH_INTERVAL_MS,
  ownQuery,
  refreshQueries,
  trackQueryFetches,
} from "./query-refresh";
import type { DispatchEvent } from "./types";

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

/**
 * What each kind `GET /api/v1/references/questions` reads a source as is to the whole-cache
 * refresh after a gap in the feed: a document's own map (`artifact`), which every text bound to
 * the document draws its `#id`s from and which the refresh reads again, or a source's binding
 * (`ask`, `comment`, `message`), which only says which document a text no read named belongs to
 * and which the refresh passes by (`isSourceBindingQuery`). A record over every kind the route's
 * own query schema declares, so a kind added to the route fails the typecheck until it is given
 * its place here.
 */
const QUESTION_READS: Record<ReferenceSourceKind, "document map" | "source binding"> = {
  artifact: "document map",
  ask: "source binding",
  comment: "source binding",
  message: "source binding",
};

const SOURCE_KINDS = Object.keys(QUESTION_READS) as ReferenceSourceKind[];

/** A text of `kind` held with no document named, whose question-map read is `questionsQuery` of
 *  it: its own map for a document, else its binding. */
function textOf(kind: ReferenceSourceKind, id = `${kind}-1`): TextSource {
  return { document: undefined, id, issue: "CORE-1", kind };
}

/** A change of a project's access, whose question-map targets reach every question-map read. */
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

    // An explicit target is no whole-cache refresh: a change of access reads every question-map
    // read the page holds, the binding of each source among them.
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

// A binding no text renders any more is passed by as a rendered one is, and the access change
// marks it stale for its next mount. A binding whose read failed - a 404 for a text of no
// document - is asked nothing by the gap, and asked again by the access change, which can change
// that answer. A document's map whose read is out when the gap's refresh comes keeps that read and
// is read again once it settles, since its answer may predate what the gap moved.
test("the whole-cache refresh passes an inactive or failed binding by, and reads a document map that was in flight once more", async () => {
  const client = newClient();
  // Each binding is observed under the key and the mark `questionsQuery` gives it.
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
      // The gap's refresh lands while the document map's first read is out.
      refreshQueries(client);
      await advance(2_000);
      expect(slow.starts.length, "the document map is read again after its read settles").toBe(2);
      expect(slow.starts[1]).toBeGreaterThanOrEqual(500);
      expect(slow.mostInFlight()).toBe(1);
      expect(client.getQueryState(inactive.queryKey)?.isInvalidated).toBe(false);
      // A failed read already stands stale (TanStack marks an error so); what the gap would add is
      // a fetch, and it sends none.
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
