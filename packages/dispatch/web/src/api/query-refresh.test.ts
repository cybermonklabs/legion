import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import {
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
import {
  questionsQuery,
  REFERENCE_READ,
  referenceNodeQuery,
} from "../features/refs/reference-queries";
import type { TextSource } from "../features/refs/text-references";
import { useQueriesOnScreen } from "../hooks/useQueriesOnScreen";
import { ApiError, type ReferenceSourceKind } from "./client";
import { eventRefreshTargets, questionMapTargets } from "./event-refresh";
import { GITHUB } from "./queries";
import { replaceQueryData } from "./query-client";
import {
  MIN_REFETCH_INTERVAL_MS,
  ownQuery,
  type RefreshTarget,
  refreshQueries,
  trackQueryFetches,
} from "./query-refresh";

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

test("a refresh during a search timeout does not repeat the search", async () => {
  const starts: Record<string, readonly number[]> = {};
  const refused = (code: string) => () =>
    Promise.reject(new ApiError(503, { code, error: "the search was refused" }));
  const cases = [
    ["SEARCH_TIMEOUT", refused("SEARCH_TIMEOUT")],
    ["DATABASE_BUSY", refused("DATABASE_BUSY")],
    ["meaning_timeout", () => ({ degraded: "meaning_timeout", items: [{ id: "ACME-1" }] })],
    ["count_timeout", () => ({ reachable: 101, total: 101, total_capped: true })],
    ["count_past_its_cap", () => ({ reachable: 101, total: 1_001, total_capped: true })],
    ["count_that_ended", () => ({ reachable: 101, total: 101 })],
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
    DATABASE_BUSY: [0, MIN_REFETCH_INTERVAL_MS],
    SEARCH_TIMEOUT: [0],
    count_past_its_cap: [0, MIN_REFETCH_INTERVAL_MS],
    count_that_ended: [0, MIN_REFETCH_INTERVAL_MS],
    count_timeout: [0],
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
    if (fetch === 1) return { degraded: "meaning_timeout", items: [{ id: "ACME-1" }] };
    if (fetch === 2 && busy) {
      return Promise.reject(new ApiError(503, { code: "DATABASE_BUSY", error: "busy" }));
    }
    return { items: [{ id: "ACME-1" }] };
  });
  try {
    await advance(2_000);
    void queryClient.refetchQueries({ queryKey: key });
    await advance(refreshAfterMs);
    if (correct) {
      replaceQueryData(queryClient, key, {
        degraded: "meaning_timeout",
        items: [{ id: "ACME-1", edited: true }],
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
  const live = servedQuery(queryClient, ["legion-issue", "CORE-1"], 50, undefined, { live: true });
  try {
    await advance(2_000);
    refreshQueries(queryClient, [{ queryKey: ["legion-issue"] }]);
    refreshQueries(queryClient);
    await advance(3_000);

    expect(live.starts).toEqual([0]);
    expect(queryClient.getQueryState(["legion-issue", "CORE-1"])?.isInvalidated).toBe(false);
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

function newVersion(issueKey: string | null): readonly RefreshTarget[] {
  return eventRefreshTargets(
    {
      actor: { id: "bob", kind: "user" },
      artifact_id: "document-1",
      created_at: "2026-12-20T00:00:00Z",
      id: 1,
      issue_key: issueKey,
      notify: true,
      payload: { artifact_id: "document-1", version: 2 },
      project: "CORE",
      seq: 1,
      type: "artifact.version",
    } as unknown as DispatchEvent,
    "alice"
  );
}

test.each(["before", "after"] as const)(
  "a missing block that nothing shows any more %s the event of the document's next version is read when it is shown again",
  async (gone) => {
    const queryClient = newClient();
    let reads = 0;
    const show = (): (() => void) =>
      new QueryObserver(queryClient, {
        ...REFERENCE_READ,
        queryFn: async () => {
          reads += 1;
          throw new ApiError(404, { code: "NOT_FOUND", error: "no such block" });
        },
        queryKey: referenceNodeQuery("dispatch://CORE/artifact/plan-md#b-typed").queryKey,
        retry: false,
      }).subscribe(() => {});
    const hide = show();
    await advance(100);
    if (gone === "before") hide();
    refreshQueries(queryClient, newVersion(null));
    if (gone === "after") hide();
    await advance(2_000);
    expect(reads).toBe(1);
    show()();
    await advance(100);
    expect(reads).toBe(2);
    const stop = show();
    await advance(2_000);
    stop();
    expect(reads).toBe(2);
  }
);

test.each([
  ["a project's document", "before", 50],
  ["a project's document", "after", 400],
  ["an issue's document", "before", 50],
  ["an issue's document", "after", 400],
] as const)(
  "a block of %s whose 404 lands %s the event of the document's next version is read once more",
  async (owner, _order, latencyMs) => {
    const queryClient = newClient();
    const address = owner === "an issue's document" ? "CORE-1/spec" : "CORE/artifact/plan-md";
    const missingAtFirst = (fetch: number) =>
      fetch === 1
        ? Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "no such block" }))
        : { edges: [], node: { id: "typed", kind: "block" } };
    const read = (reference: string) =>
      servedQuery(queryClient, referenceNodeQuery(reference).queryKey, latencyMs, missingAtFirst);
    const typed = read(`dispatch://${address}#b-typed`);
    const elsewhere = read("dispatch://OTHER/artifact/plan-md#b-typed");
    try {
      await advance(100);
      refreshQueries(queryClient, newVersion(owner === "an issue's document" ? "CORE-1" : null));
      await advance(3_000);
      expect(typed.starts).toEqual([0, MIN_REFETCH_INTERVAL_MS]);
      expect(elsewhere.starts).toEqual([0]);
    } finally {
      typed.stop();
      elsewhere.stop();
    }
  }
);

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
  const identity = { document: undefined, id, issue: "CORE-1" };
  return kind === "message" ? { ...identity, kind, authorKind: undefined } : { ...identity, kind };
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

test("a refresh that discards two queries keeps the read that the first one's read sends of the second", async () => {
  const client = newClient();
  const sent: string[] = [];
  const read = async (name: string) => {
    sent.push(name);
    return name;
  };
  const count = { queryFn: () => read("count"), queryKey: ["count"] };
  const list = new QueryObserver(client, {
    queryFn: () => {
      void client.fetchQuery({ ...count, staleTime: 0 }).catch(() => undefined);
      return read("list");
    },
    queryKey: ["list"],
  });
  const stops = [
    list.subscribe(() => undefined),
    new QueryObserver(client, { ...count, staleTime: Number.POSITIVE_INFINITY }).subscribe(
      () => undefined
    ),
  ];
  try {
    await advance(MIN_REFETCH_INTERVAL_MS + 100);
    sent.length = 0;
    refreshQueries(client, [
      { discardData: true, queryKey: ["list"] },
      { discardData: true, queryKey: ["count"] },
    ]);
    expect(client.getQueryData(["list"])).toBeUndefined();
    expect(client.getQueryData(["count"])).toBeUndefined();
    await settle();
    expect(client.getQueryData<string>(["count"])).toBe("count");
    await advance(MIN_REFETCH_INTERVAL_MS + 100);
    expect(sent).toEqual(["count", "list"]);
  } finally {
    for (const stop of stops) stop();
    client.clear();
  }
});

test("a refresh that discards a query reads it again when it cancels a read begun in the same millisecond", async () => {
  const client = newClient();
  let sent = 0;
  const stop = new QueryObserver(client, {
    queryFn: async () => {
      sent += 1;
      return sent;
    },
    queryKey: ["list"],
  }).subscribe(() => undefined);
  try {
    await advance(MIN_REFETCH_INTERVAL_MS + 100);
    expect(sent).toBe(1);
    void client.refetchQueries({ queryKey: ["list"] });
    refreshQueries(client, [{ discardData: true, queryKey: ["list"] }]);
    expect(client.getQueryData(["list"])).toBeUndefined();
    await advance(MIN_REFETCH_INTERVAL_MS + 100);
    expect(client.getQueryState(["list"])?.fetchStatus).toBe("idle");
    expect(client.getQueryData<number>(["list"])).toBe(sent);
    expect(sent).toBeGreaterThan(1);
  } finally {
    stop();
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
