import * as bunTest from "bun:test";
import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import type {
  AgentStreamFrame,
  CredentialRequestsLiveBody,
  InboxLiveBody,
} from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE, sleep } from "@legion/contracts/dispatch-api-constants";
import { LIVE_SOCKET_BUILD_RETIRED_CLOSE } from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import credentialRequestsAfter from "../../../../contracts/fixtures/live/credential_requests_after.json";
import credentialRequestsDelta from "../../../../contracts/fixtures/live/credential_requests_delta.json";
import credentialRequestsSnapshot from "../../../../contracts/fixtures/live/credential_requests_snapshot.json";
import inboxDelta from "../../../../contracts/fixtures/live/inbox_delta.json";
import inboxSnapshot from "../../../../contracts/fixtures/live/inbox_snapshot.json";
import { quietConsoleError } from "../__tests__/act-warnings";
import { realClock } from "../__tests__/fake-clock";
import {
  credentialTestList,
  errorFrame,
  type FakeLiveSocket,
  type FakeLiveSockets,
  inboxTestList,
  installFakeLiveSockets,
  listDeltaFrame,
  listSnapshotFrame,
  serveListViews,
} from "../__tests__/live-socket-harness";
import { runningPage } from "../__tests__/running-page";
import type { SocketRoundTrip } from "../lib/timing-contract";
import { BackgroundAdmission } from "./background-admission";
import {
  ApiError,
  createApiClient,
  isDeliveryNotConfigured,
  isRetryableQueryError,
} from "./client";
import { type ReloadReason, subscribeReload } from "./event-compatibility";
import {
  type LiveList,
  type LiveListName,
  listViewQuery,
  projectedReadQuery,
  useLiveAnswered,
} from "./live-list-projection";
import {
  type AgentHandlers,
  createLiveSocket,
  type EventsHandlers,
  LIVE_SOCKET_STUCK_MS,
  type LiveListBody,
  type LiveListViewReport,
  type LiveSocket,
  type LiveSocketPill,
  type LiveSocketState,
  liveFeedUp,
  liveSocketFor,
  onLiveFeedBack,
  RECONNECT_SPREAD_MS,
  reconnectDelayMs,
  useLiveSocketPill,
} from "./live-socket";
import { DispatchQueryClient } from "./query-client";
import { refreshQueries } from "./query-refresh";
import { BACKGROUND_READ, INTERACTIVE_READ } from "./read-purpose";
import { webBrowserIdentifier, webSocketParameters, webTabIdentifier } from "./request-context";
import type {
  CredentialPendingResponse,
  DeliveryLiveBody,
  DeliveryLiveDelta,
  DeliveryLiveRevs,
  DeliveryLiveSnapshot,
  DeliveryLiveView,
  DeliveryPR,
  DeliveryTimelineWithMeasures,
  InboxRow,
  LiveEventFrame,
  LiveServerFrame,
} from "./types";

const view: DeliveryLiveView = { kind: "timeline", window: { preset: 28 }, query: "" };
const key = ["delivery", "timeline", view] as const;

const emptyCounts = {
  repo: {},
  parent_agent: {},
  session: {},
  issue: {},
  priority: {},
  component: {},
  author: {},
  rework: {},
  deployed: {},
};

const pr: DeliveryPR = {
  additions: null,
  author: "octocat",
  components: [],
  created_at: "2026-10-01T01:00:00Z",
  deletions: null,
  deploy_run: null,
  deployed_at: null,
  deployed_status: "waiting",
  first_commit_at: null,
  id: "acme/widgets#1",
  issue: null,
  issue_title: null,
  merged_at: "2026-10-01T01:00:00Z",
  number: 1,
  parent_agent: null,
  partial: false,
  priority: null,
  priority_from: null,
  repo: "acme/widgets",
  rework: false,
  sessions: [],
  title: "feat: one",
  unfetchable_reason: null,
  url: "https://github.com/acme/widgets/pull/1",
};

const body = {
  window: { from: "2026-09-03T00:00:00Z", to: "2026-10-01T00:00:00Z" },
  prs: [],
  waiting: [],
  runs: [],
  facet_counts: emptyCounts,
  color_counts: { repo: {}, author: {}, priority: {}, component: {}, parent_agent: {} },
  components: {},
  issue_titles: {},
  freshness: {
    last_event_at: null,
    last_reconcile_at: null,
    last_error: null,
    unfetchable_count: 0,
  },
  measures: {},
  session_groups: [],
  session_titles: {},
  session_pr_counts: {},
} as unknown as DeliveryTimelineWithMeasures;

const revs: DeliveryLiveRevs = {
  items: { prs: {}, runs: {}, session_groups: {} },
  maps: {},
  counts: {},
  fields: { window: "0000000000000001" },
};

function snapshot(sub: string, seq = "40", changedAt: string | null = "2026-10-01T00:00:00Z") {
  return {
    type: "snapshot",
    sub,
    seq,
    changed_at: changedAt,
    body,
    revs,
  } satisfies DeliveryLiveSnapshot;
}

function merged(sub: string, seq = "41"): DeliveryLiveDelta {
  return {
    type: "delta",
    sub,
    seq,
    changed_at: "2026-10-01T00:01:00Z",
    set: {},
    items: { prs: { upsert: [pr], remove: [] } },
    maps: {},
    counts: { facet_counts: { repo: { "acme/widgets": 1 } } },
    revs: {
      items: { prs: { "acme/widgets#1": "aaaaaaaaaaaaaaaa" } },
      counts: { facet_counts: { repo: { "acme/widgets": "bbbbbbbbbbbbbbbb" } } },
    },
  };
}

const SESSION_A = "11111111-1111-4111-8111-111111111111";
const SESSION_B = "22222222-2222-4222-8222-222222222222";

let sockets: FakeLiveSockets;
let queryClient: QueryClient;
let live: LiveSocket;

beforeEach(() => {
  // These rows answer every frame themselves, a credential view's snapshot too.
  sockets = installFakeLiveSockets({ answerCredentialRequests: false });
  // A Dispatch client, which binds each read's fetch to its reader (`readerOf`): a list view's
  // route read after a refusal reads through it.
  queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  live = createLiveSocket(queryClient);
});

afterEach(() => {
  live.close();
  queryClient.clear();
  sockets.restore();
  if (jest.isFakeTimers()) realClock();
});

/** The page's live query options, without subscribing an observer. */
function liveObserver(liveView = view, queryKey: readonly unknown[] = key) {
  return new QueryObserver(queryClient, {
    queryKey,
    queryFn: ({ queryKey: k }) => live.subscribe(k, liveView),
    meta: { live: true },
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: false,
  });
}

/** A live query as the page reads it: queryFn subscribes, the result comes from the cache. */
function observe(liveView = view, queryKey: readonly unknown[] = key) {
  const observer = liveObserver(liveView, queryKey);
  const unsubscribe = observer.subscribe(() => {});
  return { observer, unsubscribe };
}

/** Lets the socket's pending callbacks and the query's promise chain run. */
async function settle() {
  for (let i = 0; i < 5; i += 1) await Promise.resolve();
}

/** The socket opened and the subscribe frame it sent. */
async function opened(): Promise<{ socket: FakeLiveSocket; sub: string }> {
  await settle();
  const socket = sockets.latest();
  socket.open();
  const sub = socket.subscribed("timeline").sub;
  return { socket, sub };
}

test("the snapshot is written with setQueryData and resolves the first load", async () => {
  const { observer, unsubscribe } = observe();
  try {
    const { socket, sub } = await opened();
    const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
    expect(socket.url).toBe(
      `${protocol}//${window.location.host}/ws/live?${new URLSearchParams(webSocketParameters())}`
    );
    expect(socket.subscribed("timeline")).toEqual({ type: "subscribe", sub, view });

    socket.receive(snapshot(sub));
    await settle();
    expect(observer.getCurrentResult().status).toBe("success");
    expect(queryClient.getQueryData<DeliveryTimelineWithMeasures>(key)).toEqual(body);
    expect(queryClient.getQueryState(key)?.fetchStatus).toBe("idle");
  } finally {
    unsubscribe();
  }
});

test("a delta updates the cached data and nothing refetches", async () => {
  const { unsubscribe } = observe();
  try {
    const { socket, sub } = await opened();
    socket.receive(snapshot(sub));
    await settle();

    const before = queryClient.getQueryData<DeliveryTimelineWithMeasures>(key);
    const fetches = queryClient.getQueryState(key)?.dataUpdateCount;
    socket.receive(merged(sub));
    await settle();
    const data = queryClient.getQueryData<DeliveryTimelineWithMeasures>(key);
    expect(data?.prs).toEqual([pr]);
    expect(data?.facet_counts?.repo).toEqual({ "acme/widgets": 1 });
    // A field the delta did not name is the very object the page already held.
    expect(data?.window).toBe(before?.window);
    expect(queryClient.getQueryState(key)?.dataUpdateCount).toBe((fetches ?? 0) + 1);
    expect(queryClient.getQueryState(key)?.fetchStatus).toBe("idle");
    // One subscribe, sent once: the delta re-read nothing.
    expect(socket.subscribes()).toHaveLength(1);
  } finally {
    unsubscribe();
  }
});

test("a snapshot lands in the cache even when the first load was cancelled", async () => {
  const { observer, unsubscribe } = observe();
  try {
    const { socket, sub } = await opened();
    await queryClient.cancelQueries({ queryKey: key });
    expect(queryClient.getQueryState(key)?.fetchStatus).toBe("idle");

    socket.receive(snapshot(sub));
    await settle();
    expect(queryClient.getQueryData<DeliveryTimelineWithMeasures>(key)).toEqual(body);
    expect(observer.getCurrentResult().status).toBe("success");
  } finally {
    unsubscribe();
  }
});

test("a query collected before its observer subscribed still gets its snapshot", async () => {
  // React builds the page's query while it renders and subscribes its observer in a later effect.
  // gcTime 0 can collect that first query in between; subscribing then builds a second query under
  // the same hash, and the first one's own removal notice arrives after the second subscribed.
  // Each collection is the cache's remove, called here as the gcTime 0 timer calls it: happy-dom
  // groups zero-delay timeouts into one batch an earlier test can leave pending, so a timer would
  // collect nothing in some orders.
  const cache = queryClient.getQueryCache();
  const observer = liveObserver();
  const first = observer.getCurrentQuery();
  cache.remove(first);
  expect(cache.get(first.queryHash)).toBeUndefined();
  const unsubscribe = observer.subscribe(() => {});
  try {
    await settle();
    const socket = sockets.latest();
    const second = observer.getCurrentQuery();
    expect(second).not.toBe(first);
    expect(cache.get<DeliveryLiveBody>(first.queryHash)).toBe(second);
    cache.remove(first);
    await settle();
    expect(socket.closedWith).toBeUndefined();
    socket.open();
    socket.receive(snapshot(socket.subscribed("timeline").sub));
    await settle();
    expect(observer.getCurrentResult().status).toBe("success");
    expect(queryClient.getQueryData<DeliveryTimelineWithMeasures>(key)).toEqual(body);
  } finally {
    unsubscribe();
  }
});

test("a drop reconnects with backoff and resumes with seq and revs", async () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.25);
  const { unsubscribe } = observe();
  try {
    const { socket, sub } = await opened();
    socket.receive(snapshot(sub));
    socket.receive(merged(sub, "41"));
    await settle();
    expect(live.state().state).toBe("open");

    socket.drop(1006);
    expect(live.state().state).toBe("reconnecting");
    expect(sockets.sockets).toHaveLength(1);
    // The first attempt waits its draw of the 2 s spread (0.25 of it here), then opens a new
    // socket.
    jest.advanceTimersByTime(499);
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(1);
    expect(sockets.sockets).toHaveLength(2);

    const again = sockets.latest();
    again.open();
    expect(again.subscribed("timeline")).toEqual({
      type: "subscribe",
      sub,
      view,
      resume: {
        seq: "41",
        revs: {
          ...revs,
          items: { ...revs.items, prs: { "acme/widgets#1": "aaaaaaaaaaaaaaaa" } },
          counts: { facet_counts: { repo: { "acme/widgets": "bbbbbbbbbbbbbbbb" } } },
        },
      },
    });

    // A second drop before anything arrived backs off: half of 2 s plus its draw of the other
    // half, 1,250 ms.
    again.drop(1006);
    jest.advanceTimersByTime(1_249);
    expect(sockets.sockets).toHaveLength(2);
    jest.advanceTimersByTime(1);
    expect(sockets.sockets).toHaveLength(3);
  } finally {
    random.mockRestore();
    unsubscribe();
  }
});

test("a connection error before open reconnects with backoff", async () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.75);
  const { unsubscribe } = observe();
  try {
    await settle();
    sockets.latest().fail();

    expect(live.state().state).toBe("reconnecting");
    // The first attempt waits its draw of the 2 s spread: 0.75 of it, 1,500 ms.
    jest.advanceTimersByTime(1_499);
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(1);
    expect(sockets.sockets).toHaveLength(2);
  } finally {
    random.mockRestore();
    unsubscribe();
  }
});

test("close 1012 reconnects within the first attempt's spread, whatever backoff came before", async () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.25);
  const { unsubscribe } = observe();
  try {
    const { socket, sub } = await opened();
    socket.receive(snapshot(sub));
    // A drop the page backs off from: a failure after it would wait the second attempt's delay.
    socket.drop(1006);
    jest.advanceTimersByTime(500);
    expect(sockets.sockets).toHaveLength(2);
    const again = sockets.latest();
    again.open();

    // Dispatch restarts before this socket carried a frame. Every page gets that close at the
    // same moment, so none opens at once: each waits its draw of the 2 s spread (500 ms here),
    // not the second attempt's backoff (1,250 ms).
    again.drop(1012);
    expect(sockets.sockets).toHaveLength(2);
    jest.advanceTimersByTime(499);
    expect(sockets.sockets).toHaveLength(2);
    jest.advanceTimersByTime(1);
    expect(sockets.sockets).toHaveLength(3);
  } finally {
    random.mockRestore();
    unsubscribe();
  }
});

test("an error frame rejects the query with an ApiError carrying the code", async () => {
  const { observer, unsubscribe } = observe();
  try {
    const { socket, sub } = await opened();
    socket.receive({
      type: "error",
      sub,
      code: "DELIVERY_NOT_CONFIGURED",
      message: "delivery is not configured",
    });
    await settle();
    const result = observer.getCurrentResult();
    expect(result.status).toBe("error");
    expect(result.error).toBeInstanceOf(ApiError);
    expect(isDeliveryNotConfigured(result.error)).toBe(true);
    expect((result.error as ApiError).message).toBe("delivery is not configured");

    // Once configured, the page's refetch subscribes again and the snapshot lands.
    void observer.refetch();
    await settle();
    const retried = socket.subscribes().at(-1);
    expect(retried?.sub).not.toBe(sub);
    if (retried === undefined) throw new Error("no new subscription");
    socket.receive(snapshot(retried.sub));
    await settle();
    expect(observer.getCurrentResult().status).toBe("success");
  } finally {
    unsubscribe();
  }
});

// While a release rolls out, the socket can reach a process of an older build that refuses a frame
// this page sends. For any subscription but a list view - here a delivery view - the page closes
// that socket and reconnects with the lost socket's backoff, as each reconnect may reach another
// process, and the new socket subscribes again.
test("an INVALID_FRAME for a delivery view the page holds opens a new socket", async () => {
  jest.useFakeTimers();
  // Each reconnect waits a draw of its delay (`reconnectDelayMs`); pinned at 0.625, the first
  // waits 1,250 ms of the 2 s spread and the second 1,625 ms of its 1 to 2 s.
  const random = spyOn(Math, "random").mockReturnValue(0.625);
  const { observer, unsubscribe } = observe();
  try {
    const { socket, sub } = await opened();
    socket.receive(snapshot(sub));
    await settle();

    socket.receive({
      type: "error",
      sub,
      code: "INVALID_FRAME",
      message: "type must be subscribe or unsubscribe",
    });
    expect(socket.closedWith).toBe(4000);
    expect(live.state().state).toBe("reconnecting");
    // The page keeps the data it holds while it reconnects.
    expect(queryClient.getQueryData<DeliveryTimelineWithMeasures>(key)).toEqual(body);
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(1_249);
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(1);
    expect(sockets.sockets).toHaveLength(2);

    const again = sockets.latest();
    again.open();
    expect(again.subscribed("timeline")).toMatchObject({ sub });
    // A second refusal waits twice as long: the refusal did not reset the backoff.
    again.receive({
      type: "error",
      sub,
      code: "INVALID_FRAME",
      message: "type must be subscribe or unsubscribe",
    });
    expect(again.closedWith).toBe(4000);
    jest.advanceTimersByTime(1_624);
    expect(sockets.sockets).toHaveLength(2);
    jest.advanceTimersByTime(1);
    expect(sockets.sockets).toHaveLength(3);

    // The process the third socket reaches serves the subscription.
    const served = sockets.latest();
    served.open();
    served.receive(snapshot(served.subscribed("timeline").sub, "42"));
    await settle();
    expect(live.state().state).toBe("open");
    expect(observer.getCurrentResult().data).toEqual(body);
  } finally {
    random.mockRestore();
    unsubscribe();
  }
});

test("the last observer leaving unsubscribes", async () => {
  const first = observe();
  const second = observe();
  const { socket, sub } = await opened();
  socket.receive(snapshot(sub));
  await settle();
  expect(socket.subscribes()).toHaveLength(1);

  first.unsubscribe();
  expect(socket.sent.filter((frame) => frame.type === "unsubscribe")).toHaveLength(0);
  second.unsubscribe();
  expect(socket.sent.at(-1)).toEqual({ type: "unsubscribe", sub });
  // A frame for it still in flight writes nothing.
  socket.receive(merged(sub));
  expect(queryClient.getQueryData<DeliveryTimelineWithMeasures>(key)?.prs).toEqual([]);
  // With nothing subscribed the socket closes, once nothing subscribes again within the task.
  await settle();
  expect(socket.closedWith).toBe(1000);
});

test("a socket silent past three heartbeats is replaced when the tab becomes visible", async () => {
  jest.useFakeTimers();
  const start = Date.now();
  jest.setSystemTime(start);
  const { unsubscribe } = observe();
  try {
    const { socket, sub } = await opened();
    socket.receive(snapshot(sub));

    jest.setSystemTime(start + 44_000);
    document.dispatchEvent(new Event("visibilitychange"));
    expect(sockets.sockets).toHaveLength(1);
    expect(socket.closedWith).toBeUndefined();

    jest.setSystemTime(start + 46_000);
    document.dispatchEvent(new Event("visibilitychange"));
    expect(socket.closedWith).toBe(4000);
    jest.advanceTimersByTime(0);
    expect(sockets.sockets).toHaveLength(2);
    sockets.latest().open();
    expect(sockets.latest().subscribed("timeline").resume).toMatchObject({ seq: "40" });
  } finally {
    unsubscribe();
  }
});

test("heartbeats keep a quiet socket from being replaced, and 46 s with no frame replaces it", async () => {
  jest.useFakeTimers();
  const start = Date.now();
  jest.setSystemTime(start);
  const { unsubscribe } = observe();
  try {
    const { socket, sub } = await opened();
    socket.receive(snapshot(sub));

    // Nothing changes for a minute, but the server's heartbeat arrives every 15 s.
    for (const at of [15_000, 30_000, 45_000, 60_000]) {
      jest.setSystemTime(start + at);
      socket.receive({ type: "heartbeat" });
    }
    jest.setSystemTime(start + 70_000);
    document.dispatchEvent(new Event("visibilitychange"));
    expect(socket.closedWith).toBeUndefined();
    expect(sockets.sockets).toHaveLength(1);
    // A heartbeat writes nothing to the cache and moves no change time.
    expect(queryClient.getQueryData<DeliveryTimelineWithMeasures>(key)).toEqual(body);
    expect(live.state().changedAt).toBe("2026-10-01T00:00:00Z");

    // Then the heartbeats stop: 46 s after the last one, the tab coming back replaces the socket.
    jest.setSystemTime(start + 106_000);
    document.dispatchEvent(new Event("visibilitychange"));
    expect(socket.closedWith).toBe(4000);
    jest.advanceTimersByTime(0);
    expect(sockets.sockets).toHaveLength(2);
  } finally {
    unsubscribe();
  }
});

test("state is open with the last change time, reconnecting since <t>, or closed", async () => {
  jest.useFakeTimers();
  const start = Date.parse("2026-10-12T10:00:00Z");
  jest.setSystemTime(start);
  expect(live.state()).toEqual({
    state: "closed",
    since: null,
    stuck: false,
    resuming: false,
    changedAt: null,
    verdict: null,
  });

  const { unsubscribe } = observe();
  const { socket, sub } = await opened();
  socket.receive(snapshot(sub, "40", "2026-10-12T09:58:00Z"));
  expect(live.state()).toEqual({
    state: "open",
    since: null,
    stuck: false,
    resuming: false,
    changedAt: "2026-10-12T09:58:00Z",
    verdict: null,
  });
  socket.receive(merged(sub));
  expect(live.state().changedAt).toBe("2026-10-01T00:01:00Z");

  const verdict = {
    type: "freshness" as const,
    freshness: { ...body.freshness, last_error: "rate limited" },
    stale: ["prs"],
  };
  socket.receive(verdict);
  expect(live.state().verdict).toEqual({ freshness: verdict.freshness, stale: ["prs"] });

  jest.setSystemTime(start + 5_000);
  socket.drop(1006);
  expect(live.state()).toMatchObject({ state: "reconnecting", since: start + 5_000 });

  unsubscribe();
  await settle();
  expect(live.state().state).toBe("closed");
});

test("for each run a delta upserts, an open drill-down's run is read again", async () => {
  const { unsubscribe } = observe();
  let runReads = 0;
  const run = new QueryObserver(queryClient, {
    queryKey: ["delivery", "run", 42],
    queryFn: async () => {
      runReads += 1;
      return { id: 42, url: "", jobs: [] };
    },
  });
  const stopRun = run.subscribe(() => {});
  try {
    const { socket, sub } = await opened();
    socket.receive(snapshot(sub));
    await settle();
    expect(runReads).toBe(1);

    // A delta that changes no run reads nothing; one that upserts run 42 reads its drill-down.
    socket.receive(merged(sub));
    await settle();
    expect(runReads).toBe(1);
    socket.receive({
      ...merged(sub, "42"),
      items: { runs: { upsert: [{ id: 42 } as never], remove: [] } },
      counts: {},
      revs: { items: { runs: { "42": "cccccccccccccccc" } } },
    });
    await settle();
    expect(runReads).toBe(2);
  } finally {
    stopRun();
    unsubscribe();
  }
});

test("refreshQueries neither cancels nor invalidates a live query on its first load", async () => {
  let ordinaryCalls = 0;
  const ordinary = new QueryObserver(queryClient, {
    queryKey: ["issues"],
    queryFn: () => {
      ordinaryCalls += 1;
      return new Promise<string>(() => {});
    },
  });
  const stopOrdinary = ordinary.subscribe(() => {});
  const subscribed: unknown[] = [];
  const subscribe = live.subscribe.bind(live);
  live.subscribe = ((queryKey, liveView) => {
    subscribed.push(queryKey);
    return subscribe(queryKey, liveView);
  }) as LiveSocket["subscribe"];
  const { unsubscribe } = observe();
  try {
    await settle();
    expect(subscribed).toHaveLength(1);
    expect(ordinaryCalls).toBe(1);

    refreshQueries(queryClient);
    await settle();
    // The live query's first load is still the one in flight, its queryFn run once.
    expect(queryClient.getQueryState(key)?.fetchStatus).toBe("fetching");
    expect(queryClient.getQueryState(key)?.isInvalidated).toBe(false);
    expect(subscribed).toHaveLength(1);
    // The ordinary one is marked stale and its first load is left to land, not cancelled.
    expect(queryClient.getQueryState(["issues"])?.isInvalidated).toBe(true);
    expect(ordinaryCalls).toBe(1);

    const { socket, sub } = await opened();
    socket.receive(snapshot(sub));
    await settle();
    expect(queryClient.getQueryData<DeliveryTimelineWithMeasures>(key)).toEqual(body);
    refreshQueries(queryClient);
    await settle();
    expect(queryClient.getQueryState(key)?.isInvalidated).toBe(false);
    expect(subscribed).toHaveLength(1);
  } finally {
    stopOrdinary();
    unsubscribe();
  }
});

test("the first reconnect is spread over [0, 2 s); later ones back off within [d/2, d), capped at 30 s", () => {
  expect(reconnectDelayMs(0, () => 0)).toBe(0);
  expect(reconnectDelayMs(0, () => 0.5)).toBe(1_000);
  expect(reconnectDelayMs(0, () => 0.999)).toBeCloseTo(1_998);
  // d = min(1 s × 2^attempt, 30 s): the lowest draw waits d/2, the highest just under d.
  for (const [attempt, d] of [
    [1, 2_000],
    [2, 4_000],
    [3, 8_000],
    [4, 16_000],
    [5, 30_000],
    [10, 30_000],
  ] as const) {
    expect(reconnectDelayMs(attempt, () => 0)).toBe(d / 2);
    expect(reconnectDelayMs(attempt, () => 0.999)).toBeCloseTo(d / 2 + 0.999 * (d / 2));
    expect(reconnectDelayMs(attempt, () => 0.999)).toBeLessThan(d);
  }
});

test("the first reconnect's wait is its draw times the window, so a scaled draw scales the wait", () => {
  // What this holds up: the delivery probe sets its own first-attempt spread by scaling this
  // function's random source instead of restating the arithmetic. `reconnectWaitMs(0, spreadMs,
  // random)` in `packages/dispatch/e2e/delivery-live-probe.ts` calls `reconnectDelayMs(0, () =>
  // random() * (spreadMs / RECONNECT_SPREAD_MS))`, so `--reconnect-spread-ms <n>` draws from
  // [0, n) only while attempt 0's wait is the draw times the window. A `Math.min`, a floor or a
  // clamp added to attempt 0 can keep the three points the row above pins and still change what
  // that option means, with nothing red: a clamp at 1,999 ms passes that row and fails this one.
  // So this row asserts the property across the window rather than at a value.
  //
  // Exact rather than to a tolerance: each side runs the same multiplication of the same doubles
  // that the function runs, so both round the same way, and halving or doubling scales a double
  // by a power of two, which IEEE arithmetic does without rounding.
  for (const draw of [0, 0.001, 0.1, 0.25, 0.5, 0.75, 0.9999]) {
    expect(reconnectDelayMs(0, () => draw)).toBe(draw * RECONNECT_SPREAD_MS);
    expect(reconnectDelayMs(0, () => draw)).toBe(reconnectDelayMs(0, () => draw / 2) * 2);
  }
  // A factor that is not a power of two rounds twice, once in the draw and once in the wait, so
  // this one is held to the tolerance the rows above use.
  for (const factor of [0.3, 0.7]) {
    for (const draw of [0.1, 0.25, 0.9]) {
      expect(reconnectDelayMs(0, () => draw * factor)).toBeCloseTo(
        reconnectDelayMs(0, () => draw) * factor
      );
    }
  }
});

test("first reconnects drawn from a seeded source spread evenly over the 2 s window", () => {
  // mulberry32: a small seeded generator, so the draw is the same on every run.
  let state = 0x5eed;
  const seeded = () => {
    state = (state + 0x6d2b79f5) | 0;
    let t = Math.imul(state ^ (state >>> 15), 1 | state);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4_294_967_296;
  };
  const buckets = new Array<number>(RECONNECT_SPREAD_MS / 100).fill(0);
  for (let draw = 0; draw < 1_000; draw += 1) {
    const delay = reconnectDelayMs(0, seeded);
    expect(delay).toBeGreaterThanOrEqual(0);
    expect(delay).toBeLessThan(RECONNECT_SPREAD_MS);
    const bucket = Math.floor(delay / 100);
    buckets[bucket] = (buckets[bucket] ?? 0) + 1;
  }
  // A uniform spread puts about 50 of the 1,000 in each 100 ms bucket; a fixed delay, or one
  // bunched near any moment, puts far more than 100 in one.
  expect(Math.max(...buckets)).toBeLessThanOrEqual(100);
});

/** An event feed as the page keeps one: it adopts `events_start`'s id while it holds no cursor and
 *  each event's id after that, and records every call the socket makes - each start's `afterGap`
 *  in `gaps` and its `replayComplete` in `replays`. */
function eventFeed() {
  let cursor: string | null = null;
  const starts: string[] = [];
  const gaps: boolean[] = [];
  const replays: boolean[] = [];
  const events: { id: string; event: unknown }[] = [];
  const handlers: EventsHandlers = {
    since: () => cursor,
    onStart: (since, afterGap, replayComplete) => {
      starts.push(since);
      gaps.push(afterGap);
      replays.push(replayComplete);
      cursor ??= since;
    },
    onEvent: (id, event) => {
      events.push({ id, event });
      cursor = id;
    },
  };
  return { handlers, starts, gaps, replays, events };
}

/** Dispatch starts the event feed `socket` carries after `since`, saying whether its replay covers
 *  the gap. */
function startFeed(socket: FakeLiveSocket, since = "0", replayComplete = false) {
  socket.receive({
    type: "events_start",
    sub: socket.subscribed("events").sub,
    since,
    replay_complete: replayComplete,
  });
}

/** The draw `restart` makes in the first attempt's spread: near its start but not at it, since a
 *  timer of 0 ms on Bun's fake clock does not always fire. */
const RESTART_DRAW = 0.01;

/** Dispatch restarts under `socket` (close 1012), and the page's reconnect, which waits within the
 *  first attempt's spread, opens the next socket on the fake clock. The clock moves only to that
 *  draw, not across the whole spread, so a timer the page set before the close and due later - a
 *  refused subscription's retry - is still waiting when the next socket opens. */
function restart(socket: FakeLiveSocket): void {
  const random = spyOn(Math, "random").mockReturnValue(RESTART_DRAW);
  try {
    socket.drop(1012);
    jest.advanceTimersByTime(Math.ceil(RESTART_DRAW * RECONNECT_SPREAD_MS));
  } finally {
    random.mockRestore();
  }
}

/** An agent live view's handlers, recording every call in order. */
function agentView() {
  const seen: [string, unknown][] = [];
  const handlers: AgentHandlers = {
    onResponder: (data) => {
      seen.push(["responder", data]);
    },
    onReplay: (data) => {
      seen.push(["replay", data]);
    },
    onFrame: (data) => {
      seen.push(["frame", data]);
    },
    onEnded: (reason) => {
      seen.push(["ended", reason]);
    },
    onUnavailable: (code, message) => {
      seen.push(["unavailable", { code, message }]);
    },
  };
  return { handlers, seen };
}

/** The subscribe frame `socket` sent last for session `id`'s agent view. */
function agentSubscription(socket: FakeLiveSocket, id: string) {
  const frame = socket
    .subscribes()
    .filter((sent) => sent.view.kind === "agent" && sent.view.session_id === id)
    .at(-1);
  if (frame === undefined) throw new Error(`no agent subscription for ${id} was sent`);
  return frame;
}

/** Fails every socket the page opens from here on, as a server that refuses every handshake does,
 *  while the clock runs `ms` forward. */
function refuseEveryOpen(ms: number, step = 500) {
  for (let ran = 0; ran < ms; ran += step) {
    jest.advanceTimersByTime(step);
    const socket = sockets.sockets.at(-1);
    if (socket !== undefined && socket.readyState === 0) socket.drop(1006);
  }
}

test("the first open shows no reconnecting state", async () => {
  const states: string[] = [];
  const stopStates = live.onState((state) => {
    states.push(state.state);
  });
  const { unsubscribe } = observe();
  try {
    await settle();
    expect(live.state()).toMatchObject({ state: "connecting", since: null, stuck: false });
    sockets.latest().open();
    expect(live.state()).toMatchObject({ state: "open", since: null, stuck: false });
    expect(states).toContain("connecting");
    expect(states).not.toContain("reconnecting");
  } finally {
    stopStates();
    unsubscribe();
  }
});

test("a 4001 reopens at once, keeps state open and resubscribes every kind", async () => {
  const { unsubscribe } = observe();
  const feed = eventFeed();
  const agent = agentView();
  const stopFeed = live.subscribeEvents(feed.handlers);
  const stopAgent = live.subscribeAgent(SESSION_A, agent.handlers);
  const states: string[] = [];
  const stopStates = live.onState((state) => {
    states.push(state.state);
  });
  try {
    const { socket, sub } = await opened();
    socket.receive(snapshot(sub));
    const events = socket.subscribed("events").sub;
    const agentSub = agentSubscription(socket, SESSION_A).sub;
    socket.receive({ type: "events_start", sub: events, since: "7", replay_complete: false });

    socket.drop(LIVE_SOCKET_MAX_AGE_CLOSE);
    // No backoff, and nothing for a pill or the freshness row to show.
    expect(sockets.sockets).toHaveLength(2);
    expect(live.state()).toMatchObject({ state: "open", since: null, stuck: false });
    const again = sockets.latest();
    again.open();
    expect(again.subscribed("timeline")).toEqual({
      type: "subscribe",
      sub,
      view,
      resume: { seq: "40", revs },
    });
    expect(again.subscribed("events")).toEqual({
      type: "subscribe",
      sub: events,
      view: { kind: "events" },
      resume: { since: "7" },
    });
    expect(again.subscribed("agent")).toEqual({
      type: "subscribe",
      sub: agentSub,
      view: { kind: "agent", session_id: SESSION_A },
    });
    expect(again.subscribes()).toHaveLength(3);
    startFeed(again, "7");
    expect(feed.gaps).toEqual([false, false]);
    expect(states.filter((state) => state !== "open")).toEqual([]);
  } finally {
    stopStates();
    stopAgent();
    stopFeed();
    unsubscribe();
  }
});

// A rotation shows nothing only while the socket it opens connects. A reopen that fails is a loss
// like any other: the page reads `reconnecting`, the pill shows, and the feed's next start reports
// the gap, since events may have committed while no socket carried it.
test("a 4001 whose reopen fails reads reconnecting, shows the pill and reports a gap at the next start", () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const shared = liveSocketFor(client);
  const feed = eventFeed();
  const stopFeed = shared.subscribeEvents(feed.handlers);
  const pill = renderHook(() => useLiveSocketPill(), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  try {
    const socket = sockets.latest();
    act(() => socket.open());
    act(() => startFeed(socket, "7"));
    expect(pill.result.current).toBe("none");

    act(() => socket.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    expect(sockets.sockets).toHaveLength(2);
    expect(shared.state().state).toBe("open");
    expect(pill.result.current).toBe("none");

    // The rotation's own socket fails its handshake.
    act(() => sockets.latest().drop(1006));
    expect(shared.state().state).toBe("reconnecting");
    expect(pill.result.current).toBe("reconnecting");

    act(() => jest.advanceTimersByTime(reconnectDelayMs(0) * 2));
    expect(sockets.sockets).toHaveLength(3);
    const again = sockets.latest();
    act(() => again.open());
    expect(again.subscribed("events").resume).toEqual({ since: "7" });
    act(() => startFeed(again, "7"));
    expect(feed.gaps).toEqual([false, true]);
    expect(pill.result.current).toBe("none");
  } finally {
    pill.unmount();
    stopFeed();
    shared.close();
    client.clear();
    random.mockRestore();
  }
});

test("a 1012 reopens within the first attempt's spread and reports a gap to the event feed", () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const feed = eventFeed();
  const stop = live.subscribeEvents(feed.handlers);
  try {
    sockets.latest().open();
    startFeed(sockets.latest());
    expect(feed.gaps).toEqual([false]);

    sockets.latest().drop(1012);
    expect(live.state().state).toBe("reconnecting");
    // Half of the 2 s spread: every page Dispatch's restart closed comes back over two seconds.
    jest.advanceTimersByTime(999);
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(1);
    expect(sockets.sockets).toHaveLength(2);
    sockets.latest().open();
    expect(live.state()).toMatchObject({ state: "open", since: null });
    startFeed(sockets.latest());
    expect(feed.gaps).toEqual([false, true]);
  } finally {
    random.mockRestore();
    stop();
  }
});

// A browser sets no header on a websocket, so the socket names the page's build, its browser and
// its tab in its address, on its first connect and on each reconnect, which is how Dispatch tells
// a socket of one build, browser and tab from another's.
test("the socket address names the build, the browser and the tab, and so does every reconnect", () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const script = runningPage("/assets/index-current.js");
  const stop = live.subscribeEvents(eventFeed().handlers);
  try {
    sockets.latest().open();
    startFeed(sockets.latest());
    // Dispatch restarts: the page reopens within the first attempt's spread.
    sockets.latest().drop(1012);
    jest.advanceTimersByTime(1_000);
    expect(sockets.sockets).toHaveLength(2);
    expect(
      sockets.sockets.map((socket) => {
        const address = new URL(socket.url);
        return [address.pathname, Object.fromEntries(address.searchParams)];
      })
    ).toEqual(
      Array.from({ length: 2 }, () => [
        "/ws/live",
        {
          web_browser: webBrowserIdentifier(),
          web_build: "/assets/index-current.js",
          web_tab: webTabIdentifier(),
        },
      ])
    );
  } finally {
    random.mockRestore();
    stop();
    script.remove();
  }
});

// Dispatch closes the socket of a retired build with 4002. Another socket would be closed the same
// way, so the page stops: no reconnect on any timer, on the network coming back or on a new
// subscription, and the shell is told to offer Reload.
test("a 4002 stops reconnecting and asks the shell for a reload", () => {
  jest.useFakeTimers();
  const reasons: ReloadReason[] = [];
  const stopReload = subscribeReload((reason) => {
    reasons.push(reason);
  });
  const stop = live.subscribeEvents(eventFeed().handlers);
  let stopLater: (() => void) | undefined;
  try {
    sockets.latest().open();
    sockets.latest().drop(LIVE_SOCKET_BUILD_RETIRED_CLOSE);
    expect(reasons).toEqual(["build-retired"]);
    expect(live.state()).toMatchObject({ state: "closed", since: null, stuck: false });

    jest.advanceTimersByTime(5 * 60_000);
    window.dispatchEvent(new Event("online"));
    stopLater = live.subscribeEvents(eventFeed().handlers);
    expect(sockets.sockets).toHaveLength(1);
    expect(live.state().state).toBe("closed");
  } finally {
    stopLater?.();
    stop();
    stopReload();
  }
});

// No socket carries a subscription of a retired page again, so each one fails as Dispatch's
// refusal of it would, and its view draws its failed line rather than waiting for ever: a delivery
// view still loading rejects, one already drawn keeps its data and reads as a failed refetch, an
// agent view hears it is unavailable, and a view the page subscribes after fails at once.
test("a 4002 fails every subscription the page holds and every one it makes after", async () => {
  const answered = observe();
  const agent = agentView();
  const stops: (() => void)[] = [answered.unsubscribe];
  try {
    const { socket, sub } = await opened();
    socket.receive(snapshot(sub));
    const loading = { ...view, window: { preset: 7 } } satisfies DeliveryLiveView;
    const pending = observe(loading, ["delivery", "timeline", loading]);
    stops.push(pending.unsubscribe, live.subscribeAgent(SESSION_A, agent.handlers));
    await settle();

    socket.drop(LIVE_SOCKET_BUILD_RETIRED_CLOSE);
    await settle();
    const later = { ...view, window: { preset: 14 } } satisfies DeliveryLiveView;
    const afterwards = observe(later, ["delivery", "timeline", later]);
    stops.push(afterwards.unsubscribe);
    await settle();

    const retired = { error: { code: "BUILD_RETIRED" }, status: "error" };
    expect({
      answered: answered.observer.getCurrentResult(),
      pending: pending.observer.getCurrentResult(),
      afterwards: afterwards.observer.getCurrentResult(),
    }).toMatchObject({
      answered: { ...retired, data: body },
      pending: retired,
      afterwards: retired,
    });
    expect(agent.seen).toEqual([
      ["unavailable", expect.objectContaining({ code: "BUILD_RETIRED" })],
    ]);
    expect(sockets.sockets).toHaveLength(1);
  } finally {
    for (const stop of stops) stop();
  }
});

// The feed decides what a gap costs from what Dispatch says of its replay, so the socket hands each
// start's `replay_complete` over beside the gap it reports.
test("each events_start hands the event feed whether its replay covers the gap", () => {
  jest.useFakeTimers();
  const feed = eventFeed();
  const stop = live.subscribeEvents(feed.handlers);
  try {
    sockets.latest().open();
    startFeed(sockets.latest(), "4", false);

    restart(sockets.latest());
    sockets.latest().open();
    startFeed(sockets.latest(), "4", true);

    restart(sockets.latest());
    sockets.latest().open();
    startFeed(sockets.latest(), "2", false);
    expect(feed.gaps).toEqual([false, true, true]);
    expect(feed.replays).toEqual([false, true, false]);
  } finally {
    stop();
  }
});

test("a resubscribe after a rotation sends the since the event feed adopted from events_start", () => {
  const feed = eventFeed();
  const stop = live.subscribeEvents(feed.handlers);
  try {
    const socket = sockets.latest();
    socket.open();
    // A page that has applied no event sends no resume.
    const { sub } = socket.subscribed("events");
    expect(socket.subscribed("events")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "events" },
    });
    socket.receive({ type: "events_start", sub, since: "120", replay_complete: false });
    expect(feed.starts).toEqual(["120"]);

    socket.drop(4001);
    const again = sockets.latest();
    again.open();
    expect(again.subscribed("events")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "events" },
      resume: { since: "120" },
    });
  } finally {
    stop();
  }
});

test("an ended frame resubscribes only its subscription", async () => {
  const { unsubscribe } = observe();
  const feed = eventFeed();
  const agent = agentView();
  const stopFeed = live.subscribeEvents(feed.handlers);
  const stopAgent = live.subscribeAgent(SESSION_A, agent.handlers);
  try {
    const { socket, sub } = await opened();
    socket.receive(snapshot(sub));
    const events = socket.subscribed("events").sub;
    const agentSub = agentSubscription(socket, SESSION_A).sub;
    socket.receive({ type: "events_start", sub: events, since: "9", replay_complete: false });
    const before = socket.subscribes().length;

    socket.receive({ type: "ended", sub: events, reason: "behind" });
    expect(socket.subscribes().slice(before)).toEqual([
      { type: "subscribe", sub: events, view: { kind: "events" }, resume: { since: "9" } },
    ]);
    // Dispatch carried nothing for it in between, so its next start reports a gap.
    startFeed(socket, "9");
    expect(feed.gaps).toEqual([false, true]);

    socket.receive({ type: "ended", sub: agentSub, reason: "dropped" });
    expect(socket.subscribes().slice(before + 1)).toEqual([
      { type: "subscribe", sub: agentSub, view: { kind: "agent", session_id: SESSION_A } },
    ]);
    // The socket itself stays: nothing reconnected, and no other subscription was sent again.
    expect(sockets.sockets).toHaveLength(1);
    expect(socket.closedWith).toBeUndefined();
    expect(live.state().state).toBe("open");
  } finally {
    stopAgent();
    stopFeed();
    unsubscribe();
  }
});

// An end is an end of the view's connection to the session: the view hears it before its
// subscription is sent again, so it drops what it proved on the connection that ended before the
// new subscription's replay can arrive.
test("an agent view's ended frame calls onEnded before its subscribe is sent again", async () => {
  const { unsubscribe } = observe();
  // What the view was told, each with the agent subscribes the socket had sent by then.
  const told: [string, number][] = [];
  const stopAgent = live.subscribeAgent(SESSION_A, {
    ...agentView().handlers,
    onEnded: (reason) => {
      const sent = sockets.latest().subscribes();
      told.push([reason, sent.filter((frame) => frame.view.kind === "agent").length]);
    },
  });
  try {
    const { socket } = await opened();
    const agentSub = agentSubscription(socket, SESSION_A).sub;
    socket.receive({ type: "ended", sub: agentSub, reason: "behind" });
    socket.receive({ type: "ended", sub: agentSub, reason: "dropped" });
    // Each end reached the view before the subscribe it led to, and each was then sent again.
    expect(told).toEqual([
      ["behind", 1],
      ["dropped", 2],
    ]);
    expect(socket.subscribes().filter((frame) => frame.view.kind === "agent")).toEqual([
      { type: "subscribe", sub: agentSub, view: { kind: "agent", session_id: SESSION_A } },
      { type: "subscribe", sub: agentSub, view: { kind: "agent", session_id: SESSION_A } },
      { type: "subscribe", sub: agentSub, view: { kind: "agent", session_id: SESSION_A } },
    ]);
  } finally {
    stopAgent();
    unsubscribe();
  }
});

test("a failed handshake invalidates whoami at most every 30 s", () => {
  jest.useFakeTimers();
  // Every draw at half: each retry waits half of its spread or backoff window and half of the rest,
  // so the attempts fail at 0, 1, 2.5, 5.5, 11.5, 23.5 and 46 s.
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const whoami = ["whoami"];
  const signedIn = () => queryClient.setQueryData(whoami, { kind: "user", login: "alice" });
  const invalidated = () => queryClient.getQueryState(whoami)?.isInvalidated === true;
  signedIn();
  const stop = live.subscribeEvents(eventFeed().handlers);
  try {
    const start = Date.now();
    const invalidations: number[] = [];
    sockets.latest().fail();
    for (let ran = 0; ran < 62_000; ran += 500) {
      if (invalidated()) {
        invalidations.push(Date.now() - start);
        signedIn();
      }
      refuseEveryOpen(500);
    }
    expect(sockets.sockets).toHaveLength(7);
    expect(invalidations).toEqual([0, 46_000]);
  } finally {
    random.mockRestore();
    stop();
  }
});

test("a 1008 invalidates whoami and reconnects with backoff", () => {
  jest.useFakeTimers();
  const whoami = ["whoami"];
  queryClient.setQueryData(whoami, { kind: "user", login: "alice" });
  const stop = live.subscribeEvents(eventFeed().handlers);
  try {
    sockets.latest().open();
    expect(queryClient.getQueryState(whoami)?.isInvalidated).toBe(false);
    sockets.latest().drop(1008);
    expect(queryClient.getQueryState(whoami)?.isInvalidated).toBe(true);
    expect(live.state().state).toBe("reconnecting");
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(RECONNECT_SPREAD_MS);
    expect(sockets.sockets).toHaveLength(2);
  } finally {
    stop();
  }
});

test("a socket silent for 45 s while open is replaced", () => {
  jest.useFakeTimers();
  const feed = eventFeed();
  const stop = live.subscribeEvents(feed.handlers);
  try {
    const socket = sockets.latest();
    socket.open();
    startFeed(socket);
    // The check runs every 15 s, the tab never hidden: at 45 s the socket has been silent exactly
    // as long as it may be.
    jest.advanceTimersByTime(45_000);
    expect(socket.closedWith).toBeUndefined();
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(15_000);
    expect(socket.closedWith).toBe(4000);
    expect(sockets.sockets).toHaveLength(2);
    sockets.latest().open();
    startFeed(sockets.latest());
    expect(feed.gaps).toEqual([false, true]);

    // The server's heartbeat, every 15 s, keeps the new one.
    for (let beat = 0; beat < 8; beat += 1) {
      jest.advanceTimersByTime(15_000);
      sockets.latest().receive({ type: "heartbeat" });
    }
    expect(sockets.sockets).toHaveLength(2);
    expect(sockets.latest().closedWith).toBeUndefined();
  } finally {
    stop();
  }
});

test("two minutes of failed reconnects read as stuck, and the next open clears it", () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const stop = live.subscribeEvents(eventFeed().handlers);
  try {
    sockets.latest().open();
    const lostAt = Date.now();
    sockets.latest().drop(1006);
    expect(live.state()).toMatchObject({ state: "reconnecting", since: lostAt, stuck: false });

    refuseEveryOpen(119_500);
    expect(live.state()).toMatchObject({ state: "reconnecting", since: lostAt, stuck: false });
    refuseEveryOpen(500);
    expect(live.state()).toMatchObject({ state: "reconnecting", since: lostAt, stuck: true });

    // The page keeps trying underneath: with every draw at half, the retries open at 113.5 s and
    // 136 s (each waits 22.5 s once the backoff is capped), and the second opens.
    const attempts = sockets.sockets.length;
    jest.advanceTimersByTime(16_000);
    expect(sockets.sockets).toHaveLength(attempts + 1);
    sockets.latest().open();
    expect(live.state()).toMatchObject({ state: "open", since: null, stuck: false });
  } finally {
    random.mockRestore();
    stop();
  }
});

// Storage that refuses the browser's shared budget of background starts (`background-admission.ts`)
// holds every background read of the page for the rest of its life, so the page's own updates stop
// as they do when no socket comes back: the connection pill says so - live updates are not reaching
// this page - and offers the Reload that opens the storage anew. A person's reads and writes never
// wait for the budget, so they go on.
test("storage that refuses the background budget holds only background reads, and the connection pill says live updates are not reaching the page", async () => {
  const refusing = new BackgroundAdmission({
    indexedDB: undefined,
    locks: undefined,
    now: () => Date.now(),
    visibility: { isFocused: () => true, subscribe: () => () => {} },
    wait: sleep,
  });
  const sent: string[] = [];
  const api = createApiClient(
    async (input, init) => {
      sent.push(`${new Headers(init?.headers).get("Dispatch-Web-Read")} ${String(input)}`);
      return Response.json({ key: "CORE-1" }, { status: init?.method === "POST" ? 201 : 200 });
    },
    undefined,
    sleep,
    "initial",
    refusing
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const pill = renderHook(() => useLiveSocketPill(refusing), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  const logged = quietConsoleError();
  try {
    expect(pill.result.current).toBe("none");
    void api.reading(BACKGROUND_READ).getIssue("CORE-1");
    await act(settle);
    expect(pill.result.current).toBe("stuck");
    expect(logged).toHaveBeenCalledTimes(1);

    await api.reading(INTERACTIVE_READ).getIssue("CORE-2");
    await api.createIssue({ project: "CORE", title: "Ship the widgets" }, { key: "write-1" });
    expect(sent).toEqual(["interactive /api/v1/issues/CORE-2", "write /api/v1/issues"]);
  } finally {
    logged.mockRestore();
    pill.unmount();
    liveSocketFor(client).close();
    client.clear();
  }
});

test("one socket carries a delivery view, the event feed and two agent views", async () => {
  const { observer, unsubscribe } = observe();
  const feed = eventFeed();
  const first = agentView();
  const second = agentView();
  const stopFeed = live.subscribeEvents(feed.handlers);
  const stopFirst = live.subscribeAgent(SESSION_A, first.handlers);
  const stopSecond = live.subscribeAgent(SESSION_B, second.handlers);
  try {
    const { socket, sub } = await opened();
    expect(sockets.sockets).toHaveLength(1);
    const frames = socket.subscribes();
    expect(frames.map((frame) => frame.view)).toEqual(
      expect.arrayContaining([
        view,
        { kind: "events" },
        { kind: "agent", session_id: SESSION_A },
        { kind: "agent", session_id: SESSION_B },
      ])
    );
    expect(new Set(frames.map((frame) => frame.sub)).size).toBe(4);

    const events = socket.subscribed("events").sub;
    const agentA = agentSubscription(socket, SESSION_A).sub;
    const agentB = agentSubscription(socket, SESSION_B).sub;
    const event = { id: 11, type: "issue.updated" } as unknown as LiveEventFrame["event"];
    const frame = { commands: [], kind: "commands", seq: 1, v: 1 } satisfies AgentStreamFrame;
    socket.receive(snapshot(sub));
    socket.receive({ type: "events_start", sub: events, since: "10", replay_complete: false });
    socket.receive({ type: "event", sub: events, id: "11", event });
    socket.receive({
      type: "agent",
      sub: agentA,
      event: "responder",
      data: { v: 1, responding: true },
    });
    socket.receive({
      type: "agent",
      sub: agentB,
      event: "replay",
      data: { v: 1, session_id: SESSION_B, frames: [] },
    });
    socket.receive({ type: "agent", sub: agentA, event: "frame", data: frame });
    await settle();

    expect(observer.getCurrentResult().data).toEqual(body);
    expect(feed.starts).toEqual(["10"]);
    expect(feed.events).toEqual([{ id: "11", event }]);
    expect(first.seen).toEqual([
      ["responder", { v: 1, responding: true }],
      ["frame", frame],
    ]);
    expect(second.seen).toEqual([["replay", { v: 1, session_id: SESSION_B, frames: [] }]]);

    // Leaving one agent view unsubscribes it alone, and the socket stays for the rest.
    stopFirst();
    expect(socket.unsubscribes()).toEqual([{ type: "unsubscribe", sub: agentA }]);
    await settle();
    expect(socket.closedWith).toBeUndefined();
  } finally {
    stopSecond();
    stopFirst();
    stopFeed();
    unsubscribe();
  }
});

test("agent frames get only their socket's latest measured heartbeat round trip", () => {
  const samples: (number | undefined)[] = [];
  const agent = agentView();
  const stop = live.subscribeAgent(SESSION_A, {
    ...agent.handlers,
    onFrame: (_data, _receivedAt, roundTrip) => samples.push(roundTrip.latest()),
  });
  const receiveFrame = (socket: FakeLiveSocket) => {
    socket.receive({
      data: { commands: [], kind: "commands", seq: 1, v: 1 } satisfies AgentStreamFrame,
      event: "frame",
      sub: agentSubscription(socket, SESSION_A).sub,
      type: "agent",
    });
  };
  try {
    const first = sockets.latest();
    first.open();
    first.receive({ type: "heartbeat" });
    receiveFrame(first);
    first.receive({ round_trip_ms: 1.25, type: "heartbeat" });
    receiveFrame(first);
    first.receive({ round_trip_ms: 2.5, type: "heartbeat" });
    receiveFrame(first);

    first.drop(LIVE_SOCKET_MAX_AGE_CLOSE);
    const reopened = sockets.latest();
    reopened.open();
    receiveFrame(reopened);
    expect(samples).toEqual([undefined, 1.25, 2.5, undefined]);
  } finally {
    stop();
  }
});

test("first RTT waits end on rotation and an old socket cannot satisfy a new frame", () => {
  const sources: SocketRoundTrip[] = [];
  const outcomes: (number | undefined)[] = [];
  const cancelled = jest.fn();
  const stop = live.subscribeAgent(SESSION_A, {
    ...agentView().handlers,
    onFrame: (_data, _receivedAt, roundTrip) => sources.push(roundTrip),
  });
  const frame = (socket: FakeLiveSocket) =>
    socket.receive({
      data: { commands: [], kind: "commands", seq: 1, v: 1 } satisfies AgentStreamFrame,
      event: "frame",
      sub: agentSubscription(socket, SESSION_A).sub,
      type: "agent",
    });
  try {
    const first = sockets.latest();
    first.open();
    frame(first);
    const old = sources[0];
    if (old === undefined) throw new Error("Expected the first socket's round trip source");
    old.waitForFirst((value) => outcomes.push(value));
    const cancel = old.waitForFirst(cancelled);
    cancel();
    first.receive({ type: "heartbeat" });
    expect(outcomes).toEqual([]);
    first.drop(LIVE_SOCKET_MAX_AGE_CLOSE);
    expect(outcomes).toEqual([undefined]);

    const second = sockets.latest();
    second.open();
    frame(second);
    const current = sources[1];
    if (current === undefined) throw new Error("Expected the new socket's round trip source");
    expect(current).not.toBe(old);
    current.waitForFirst((value) => outcomes.push(value));
    first.receive({ round_trip_ms: 9, type: "heartbeat" });
    expect(outcomes).toEqual([undefined]);
    expect(current.latest()).toBeUndefined();
    second.receive({ round_trip_ms: 2, type: "heartbeat" });
    expect(outcomes).toEqual([undefined, 2]);
    second.receive({ round_trip_ms: 4, type: "heartbeat" });
    expect(current.latest()).toBe(4);
    expect(outcomes).toEqual([undefined, 2]);
    expect(cancelled).not.toHaveBeenCalled();
    const ended = jest.fn();
    old.waitForFirst(ended);
    expect(ended.mock.calls).toEqual([[undefined]]);
    const ready = jest.fn();
    current.waitForFirst(ready);
    expect(ready.mock.calls).toEqual([[4]]);
    live.close();
    expect(ready.mock.calls).toEqual([[4]]);
  } finally {
    stop();
  }
});

test.each(["close", "error", "replacement", "retired build", "shutdown"] as const)(
  "a pending first RTT wait ends once on socket %s",
  (end) => {
    jest.useFakeTimers();
    let source: SocketRoundTrip | undefined;
    const done = jest.fn();
    const stop = live.subscribeAgent(SESSION_A, {
      ...agentView().handlers,
      onFrame: (_data, _receivedAt, roundTrip) => {
        source = roundTrip;
      },
    });
    try {
      const socket = sockets.latest();
      socket.open();
      socket.receive({
        data: { commands: [], kind: "commands", seq: 1, v: 1 } satisfies AgentStreamFrame,
        event: "frame",
        sub: agentSubscription(socket, SESSION_A).sub,
        type: "agent",
      });
      if (source === undefined) throw new Error("Expected a socket round trip source");
      source.waitForFirst(done);
      switch (end) {
        case "close":
          socket.drop();
          break;
        case "error":
          socket.fail();
          break;
        case "replacement":
          window.dispatchEvent(new Event("offline"));
          break;
        case "retired build":
          socket.drop(LIVE_SOCKET_BUILD_RETIRED_CLOSE);
          break;
        case "shutdown":
          live.close();
          break;
      }
      expect(done.mock.calls).toEqual([[undefined]]);
      socket.receive({ round_trip_ms: 2, type: "heartbeat" });
      expect(done.mock.calls).toEqual([[undefined]]);
    } finally {
      stop();
    }
  }
);

// The browser check of what an open live view costs reads this count (D15, INFRA-812): at most
// two views are mounted, so at most two agent subscriptions are open, and a view that sleeps
// holds none - which is also what lets the relay's watch for that session lapse.
test("the socket reports its open agent subscriptions on the handle the registry shares", () => {
  // The live-view registry's own reading on the same handle is left where it is.
  window.__dispatchLiveViews = { views: {} };
  const stopFeed = live.subscribeEvents(eventFeed().handlers);
  const stopFirst = live.subscribeAgent(SESSION_A, agentView().handlers);

  // The event feed is no agent view: only the agent subscriptions are counted.
  expect(window.__dispatchLiveViews).toEqual({ agentSubscriptions: 1, views: {} });

  const stopSecond = live.subscribeAgent(SESSION_B, agentView().handlers);
  expect(window.__dispatchLiveViews?.agentSubscriptions).toBe(2);

  // A view that sleeps unsubscribes, and the count falls with it.
  stopFirst();
  expect(window.__dispatchLiveViews?.agentSubscriptions).toBe(1);
  stopSecond();
  stopFirst();
  expect(window.__dispatchLiveViews?.agentSubscriptions).toBe(0);

  stopFeed();
  live.close();
  expect(window.__dispatchLiveViews).toEqual({ agentSubscriptions: 0, views: {} });
});

test("an agent error frame reaches onUnavailable and is not retried", () => {
  jest.useFakeTimers();
  const agent = agentView();
  const stopFeed = live.subscribeEvents(eventFeed().handlers);
  const stopAgent = live.subscribeAgent(SESSION_A, agent.handlers);
  try {
    const socket = sockets.latest();
    socket.open();
    const { sub } = agentSubscription(socket, SESSION_A);
    socket.receive({
      type: "error",
      sub,
      code: "STREAM_UNAVAILABLE",
      message: "the session's stream is not reachable",
    });
    expect(agent.seen).toEqual([
      [
        "unavailable",
        { code: "STREAM_UNAVAILABLE", message: "the session's stream is not reachable" },
      ],
    ]);
    expect(socket.subscribes()).toHaveLength(2);

    // A reconnect resubscribes the feed and not the refused view, which the page no longer holds.
    restart(socket);
    sockets.latest().open();
    const subscribedKinds = () =>
      sockets
        .latest()
        .subscribes()
        .map((frame) => frame.view.kind);
    expect(subscribedKinds()).toEqual(["events"]);
    // Nor later: no retry of the refused view waits to be sent on the open socket.
    jest.advanceTimersByTime(10_000);
    expect(subscribedKinds()).toEqual(["events"]);
    stopAgent();
    expect(sockets.latest().unsubscribes()).toEqual([]);
    expect(agent.seen).toHaveLength(1);
  } finally {
    stopAgent();
    stopFeed();
  }
});

test("a handshake that never finishes is replaced after 45 s, and the event feed hears of the gap", () => {
  jest.useFakeTimers();
  const feed = eventFeed();
  const stop = live.subscribeEvents(feed.handlers);
  try {
    const first = sockets.latest();
    jest.advanceTimersByTime(45_000);
    expect(first.closedWith).toBeUndefined();
    jest.advanceTimersByTime(15_000);
    expect(first.closedWith).toBe(4000);
    expect(live.state().state).toBe("reconnecting");
    expect(sockets.sockets).toHaveLength(2);
    // The feed's first start follows an attempt that carried nothing, so it reports a gap.
    sockets.latest().open();
    startFeed(sockets.latest());
    expect(feed.gaps).toEqual([true]);
  } finally {
    stop();
  }
});

test("going offline closes the socket and shows reconnecting", () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const feed = eventFeed();
  const stop = live.subscribeEvents(feed.handlers);
  try {
    const socket = sockets.latest();
    socket.open();
    const lostAt = Date.now();
    window.dispatchEvent(new Event("offline"));
    expect(socket.closedWith).toBe(4000);
    expect(live.state()).toMatchObject({ state: "reconnecting", since: lostAt, stuck: false });
    // A frame still in flight on the socket the page let go writes nothing.
    socket.receive({
      type: "events_start",
      sub: socket.subscribed("events").sub,
      since: "3",
      replay_complete: false,
    });
    expect(feed.starts).toEqual([]);
    // Nothing reopens at once: the page waits out its backoff, or for the network to come back.
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(999);
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(1);
    expect(sockets.sockets).toHaveLength(2);
    sockets.latest().open();
    startFeed(sockets.latest());
    expect(feed.gaps).toEqual([true]);

    // A handshake still out when the network goes is let go the same way.
    sockets.latest().drop(1006);
    jest.advanceTimersByTime(2_000);
    expect(sockets.sockets).toHaveLength(3);
    window.dispatchEvent(new Event("offline"));
    expect(sockets.latest().closedWith).toBe(4000);
    expect(live.state().state).toBe("reconnecting");
    // With no socket left, a second `offline` changes nothing.
    window.dispatchEvent(new Event("offline"));
    expect(sockets.sockets).toHaveLength(3);
  } finally {
    random.mockRestore();
    stop();
  }
});

test("coming online reopens at once", () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const feed = eventFeed();
  const stop = live.subscribeEvents(feed.handlers);
  try {
    sockets.latest().open();
    // Three losses in a row: the next attempt waits four seconds.
    sockets.latest().drop(1006);
    jest.advanceTimersByTime(1_000);
    sockets.latest().drop(1006);
    jest.advanceTimersByTime(2_000);
    sockets.latest().drop(1006);
    const attempts = sockets.sockets.length;
    expect(attempts).toBe(3);

    window.dispatchEvent(new Event("online"));
    expect(sockets.sockets).toHaveLength(attempts + 1);
    // The backoff timer it preempted opens no second socket.
    jest.advanceTimersByTime(5_000);
    expect(sockets.sockets).toHaveLength(attempts + 1);
    // And the backoff starts over: this attempt failing waits one second again, not eight.
    sockets.latest().drop(1006);
    jest.advanceTimersByTime(1_000);
    expect(sockets.sockets).toHaveLength(attempts + 2);

    // A handshake still out, begun while the network was gone, is replaced at once.
    const pending = sockets.latest();
    window.dispatchEvent(new Event("online"));
    expect(pending.closedWith).toBe(4000);
    expect(sockets.sockets).toHaveLength(attempts + 3);
    sockets.latest().open();
    expect(live.state()).toMatchObject({ state: "open", since: null, stuck: false });
    startFeed(sockets.latest());
    expect(feed.gaps).toEqual([true]);

    // An open socket carrying frames is left alone.
    window.dispatchEvent(new Event("online"));
    expect(sockets.sockets).toHaveLength(attempts + 3);
    expect(sockets.latest().closedWith).toBeUndefined();
  } finally {
    random.mockRestore();
    stop();
  }
});

const endings = [
  ["the last subscription leaves during the backoff", "leave", "backoff"],
  ["the last subscription leaves during a handshake", "leave", "handshake"],
  ["close() is called during the backoff", "close", "backoff"],
  ["close() is called during a handshake", "close", "handshake"],
] as const;

test.each(endings)(
  "once %s, no timer or window event opens a socket or reports a state",
  async (_case, end, moment) => {
    jest.useFakeTimers();
    const random = spyOn(Math, "random").mockReturnValue(0.5);
    const stop = live.subscribeEvents(eventFeed().handlers);
    try {
      sockets.latest().open();
      // The stuck clock runs from this loss, and the first retry is a second away.
      sockets.latest().drop(1006);
      if (moment === "handshake") {
        // The retry's handshake is out, with its silence check armed.
        jest.advanceTimersByTime(1_000);
      }
      expect(sockets.sockets).toHaveLength(moment === "handshake" ? 2 : 1);
      expect(live.state().state).toBe("reconnecting");

      if (end === "leave") stop();
      else live.close();
      await settle();
      expect(live.state()).toMatchObject({ state: "closed", since: null, stuck: false });

      const opened = sockets.sockets.length;
      const reported: LiveSocketState[] = [];
      const stopStates = live.onState((state) => {
        reported.push(state);
      });
      // The browser's late close event for the socket the page let go.
      sockets.latest().drop(1006);
      jest.advanceTimersByTime(2_000);
      jest.advanceTimersByTime(LIVE_SOCKET_STUCK_MS);
      jest.advanceTimersByTime(60_000);
      document.dispatchEvent(new Event("visibilitychange"));
      window.dispatchEvent(new Event("online"));
      window.dispatchEvent(new Event("offline"));
      jest.advanceTimersByTime(60_000);
      expect(sockets.sockets).toHaveLength(opened);
      expect(reported).toEqual([]);
      stopStates();
    } finally {
      random.mockRestore();
      stop();
    }
  }
);

test("an error frame for the event feed resubscribes it after the socket's backoff", () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const feed = eventFeed();
  const stop = live.subscribeEvents(feed.handlers);
  const refusal = (sub: string) =>
    ({ type: "error", sub, code: "STREAM_UNAVAILABLE", message: "no feed" }) as const;
  try {
    const socket = sockets.latest();
    socket.open();
    const { sub } = socket.subscribed("events");
    socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
    socket.receive(refusal(sub));
    expect(socket.subscribes()).toHaveLength(1);
    jest.advanceTimersByTime(999);
    expect(socket.subscribes()).toHaveLength(1);
    jest.advanceTimersByTime(1);
    expect(socket.subscribes()).toHaveLength(2);
    expect(socket.subscribes().at(-1)).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "events" },
      resume: { since: "30" },
    });
    // No send reports the gap.
    expect(feed.gaps).toEqual([false]);

    // A second refusal in a row waits twice as long.
    socket.receive(refusal(sub));
    jest.advanceTimersByTime(1_999);
    expect(socket.subscribes()).toHaveLength(2);
    jest.advanceTimersByTime(1);
    expect(socket.subscribes()).toHaveLength(3);

    // A subscription that starts again reports the gap, once, and resets the wait.
    socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
    expect(feed.gaps).toEqual([false, true]);
    socket.receive(refusal(sub));
    jest.advanceTimersByTime(1_000);
    expect(socket.subscribes()).toHaveLength(4);
    // The socket itself stayed throughout.
    expect(sockets.sockets).toHaveLength(1);
    expect(socket.closedWith).toBeUndefined();
    expect(live.state().state).toBe("open");

    // A retry still waiting when the socket is lost is sent once, by the next socket's open.
    socket.receive(refusal(sub));
    restart(socket);
    sockets.latest().open();
    expect(sockets.latest().subscribes()).toHaveLength(1);
    jest.advanceTimersByTime(10_000);
    expect(sockets.latest().subscribes()).toHaveLength(1);

    // W19. Leaving while a retry waits tells Dispatch all the same: Dispatch holds the
    // subscription of a feed whose events ended against the socket's cap until it is
    // unsubscribed, and one it refused is no error to unsubscribe.
    sockets.latest().receive(refusal(sub));
    stop();
    expect(sockets.latest().unsubscribes()).toEqual([{ type: "unsubscribe", sub }]);
    jest.advanceTimersByTime(10_000);
    expect(sockets.latest().subscribes()).toHaveLength(1);
  } finally {
    random.mockRestore();
    stop();
  }
});

// While Dispatch cannot start the feed - its database does not answer - it ends each subscription
// a second after it is sent. An end that follows a start is sent again at once; ends with no start
// since the last send wait out the same doubling backoff a refusal does. The gap is reported once,
// when the feed starts again, not at every send.
test("ended frames with no events_start back off 1 s, 2 s, 4 s and the next start reports the gap once", () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const feed = eventFeed();
  const stop = live.subscribeEvents(feed.handlers);
  const ended = (sub: string) => ({ type: "ended", sub, reason: "behind" }) as const;
  try {
    const socket = sockets.latest();
    socket.open();
    const { sub } = socket.subscribed("events");
    socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
    expect(feed.gaps).toEqual([false]);

    // The feed had started, so its end is sent again at once.
    socket.receive(ended(sub));
    expect(socket.subscribes()).toHaveLength(2);

    for (const [index, wait] of [1_000, 2_000, 4_000].entries()) {
      socket.receive(ended(sub));
      jest.advanceTimersByTime(wait - 1);
      expect(socket.subscribes()).toHaveLength(2 + index);
      jest.advanceTimersByTime(1);
      expect(socket.subscribes()).toHaveLength(3 + index);
    }
    expect(socket.subscribes().at(-1)).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "events" },
      resume: { since: "30" },
    });
    // No send reported the gap.
    expect(feed.gaps).toEqual([false]);

    // The start reports it, once, and resets the wait: the next end is sent again at once.
    socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
    expect(feed.gaps).toEqual([false, true]);
    socket.receive(ended(sub));
    expect(socket.subscribes()).toHaveLength(6);
    expect(sockets.sockets).toHaveLength(1);
  } finally {
    random.mockRestore();
    stop();
  }
});

// W19. A feed the page drops while it waits out a backoff is one Dispatch still holds: its
// `ended` left the subscription against the socket's cap of them, and a page that said nothing
// would spend a slot per such feed until the socket went. The page's `unsubscribe` releases it,
// and nothing is sent afterwards.
test("a feed dropped during its backoff is unsubscribed, so its slot goes back", () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const feed = eventFeed();
  const stop = live.subscribeEvents(feed.handlers);
  try {
    const socket = sockets.latest();
    socket.open();
    const { sub } = socket.subscribed("events");
    // Ended before it ever started: the page waits out the backoff before sending it again.
    socket.receive({ type: "ended", sub, reason: "behind" });
    expect(socket.subscribes()).toHaveLength(1);

    stop();
    expect(socket.unsubscribes()).toEqual([{ type: "unsubscribe", sub }]);
    jest.advanceTimersByTime(60_000);
    expect(socket.subscribes()).toHaveLength(1);
  } finally {
    random.mockRestore();
    stop();
  }
});

/**
 * How to ask whether the live feed is up (`liveFeedUp`): up only while the
 * client's socket is open and Dispatch has started the event feed's subscription on it
 * (`events_start`) since the page last sent it, so that while Dispatch cannot start the feed with
 * the socket still open - its database not answering - the answer is down. And how a listener
 * hears the feed come back after a gap (`onLiveFeedBack`), with whether Dispatch replayed the
 * gap whole. Neither opens a socket. Each case drives the page's own live socket over the fake
 * one the test installs, as Dispatch would.
 */
bunTest.describe("live feed", () => {
  let client: QueryClient;

  beforeEach(() => {
    jest.useFakeTimers();
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  });

  afterEach(() => {
    client.clear();
  });

  /** The client's live socket with the event feed subscribed on it, as the shell's event feed holds
   *  it; ends both once `run` is done. */
  function withFeed(run: (stop: () => void) => void): void {
    const live = liveSocketFor(client);
    const stop = live.subscribeEvents({
      onEvent: () => undefined,
      onStart: () => undefined,
      since: () => null,
    });
    try {
      run(stop);
    } finally {
      stop();
      live.close();
    }
  }

  test("the live feed reads down while its socket is not open", () => {
    // Each reconnect waits the middle of its spread.
    const random = spyOn(Math, "random").mockReturnValue(0.5);
    try {
      withFeed(() => {
        expect(liveFeedUp(client), "a socket still connecting").toBe(false);
        sockets.latest().open();
        sockets.latest().drop(1006);
        expect(liveFeedUp(client), "a socket lost").toBe(false);
      });
    } finally {
      random.mockRestore();
    }
  });

  test("the live feed reads down while Dispatch has ended its subscription on a socket still open", () => {
    // The backoff before the page sends the feed again: 1 s, at the middle of its spread.
    const random = spyOn(Math, "random").mockReturnValue(0.5);
    try {
      withFeed(() => {
        const socket = sockets.latest();
        socket.open();
        const { sub } = socket.subscribed("events");
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
        // Dispatch ends the feed after its start, the page sends it again at once, and Dispatch
        // ends that send too with no start: the page waits out a backoff, the socket open.
        socket.receive({ type: "ended", sub, reason: "behind" });
        socket.receive({ type: "ended", sub, reason: "behind" });
        expect(socket.readyState, "the socket stays open").toBe(1);
        expect(liveFeedUp(client), "the feed ended and not sent again").toBe(false);
        jest.advanceTimersByTime(1_000);
        expect(socket.subscribes(), "the feed sent again after the backoff").toHaveLength(3);
        expect(liveFeedUp(client), "the feed sent again, not started yet").toBe(false);
        // Dispatch refusing that send is the same: the page waits out a longer backoff, 2 s.
        socket.receive({ type: "error", sub, code: "STREAM_UNAVAILABLE", message: "no feed" });
        expect(liveFeedUp(client), "the feed refused").toBe(false);
        jest.advanceTimersByTime(2_000);
        expect(socket.subscribes(), "the feed sent again after the refusal").toHaveLength(4);
        expect(liveFeedUp(client), "the feed sent again, still not started").toBe(false);
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
        expect(liveFeedUp(client), "the feed Dispatch started again").toBe(true);
      });
    } finally {
      random.mockRestore();
    }
  });

  // Dispatch can refuse the feed after it started it, the socket staying open: it then holds no
  // subscription, and the page sends the feed again only after a backoff. From the refusal until
  // Dispatch starts the next send, no event can arrive, so the feed is down.
  test("the live feed reads down once Dispatch refuses a subscription it had started", () => {
    // The backoff before the page sends the feed again: 1 s, at the middle of its spread.
    const random = spyOn(Math, "random").mockReturnValue(0.5);
    try {
      withFeed(() => {
        const socket = sockets.latest();
        socket.open();
        const { sub } = socket.subscribed("events");
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
        expect(liveFeedUp(client), "the feed Dispatch started").toBe(true);
        socket.receive({ type: "error", sub, code: "STREAM_UNAVAILABLE", message: "no feed" });
        expect(socket.readyState, "the socket stays open").toBe(1);
        expect(socket.subscribes(), "the feed not sent again yet").toHaveLength(1);
        expect(liveFeedUp(client), "the started feed refused, its next send waiting").toBe(false);
      });
    } finally {
      random.mockRestore();
    }
  });

  test("the live feed reads up once Dispatch has started its subscription on the open socket", () => {
    // The reconnect after a lost socket waits the middle of its first attempt's spread: 1 s.
    const random = spyOn(Math, "random").mockReturnValue(0.5);
    try {
      withFeed(() => {
        const socket = sockets.latest();
        socket.open();
        expect(liveFeedUp(client), "the feed sent on the open socket, not started yet").toBe(false);
        const { sub } = socket.subscribed("events");
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
        expect(liveFeedUp(client), "the feed started").toBe(true);
        // An end after a start is sent again at once, which is down until Dispatch starts it.
        socket.receive({ type: "ended", sub, reason: "behind" });
        expect(socket.subscribes(), "the feed sent again at once").toHaveLength(2);
        expect(liveFeedUp(client), "the feed sent again, not started yet").toBe(false);
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: true });
        expect(liveFeedUp(client), "the feed started again").toBe(true);
        // A socket lost after a start: the next one sends the feed again, down until its start.
        socket.drop(1006);
        jest.advanceTimersByTime(1_000);
        const next = sockets.latest();
        expect(next, "the socket opened after the loss").not.toBe(socket);
        next.open();
        expect(liveFeedUp(client), "the feed sent on the next socket, not started yet").toBe(false);
        next.receive({ type: "events_start", sub, since: "30", replay_complete: true });
        expect(liveFeedUp(client), "the feed started on the next socket").toBe(true);
      });
    } finally {
      random.mockRestore();
    }
  });

  test("the live feed reads down on a new socket until Dispatch starts it, even to a listener of the socket's opening", () => {
    const random = spyOn(Math, "random").mockReturnValue(0.5);
    try {
      withFeed(() => {
        const socket = sockets.latest();
        socket.open();
        const { sub } = socket.subscribed("events");
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
        expect(liveFeedUp(client), "the feed started on the first socket").toBe(true);

        socket.drop(1006);
        const heard: boolean[] = [];
        const stopStates = liveSocketFor(client).onState((state) => {
          if (state.state === "open") heard.push(liveFeedUp(client));
        });
        try {
          jest.advanceTimersByTime(1_000);
          const next = sockets.latest();
          expect(next, "the socket opened after the loss").not.toBe(socket);
          next.open();
          expect(heard, "the feed at the new socket's opening").toEqual([false]);
          const { sub: resumed } = next.subscribed("events");
          next.receive({ type: "events_start", sub: resumed, since: "30", replay_complete: true });
          expect(liveFeedUp(client), "the feed started on the new socket").toBe(true);
        } finally {
          stopStates();
        }
      });
    } finally {
      random.mockRestore();
    }
  });

  test("asking how the live feed stands opens no socket", () => {
    expect(liveFeedUp(client), "a client with no socket").toBe(false);
    expect(sockets.sockets, "the sockets the page opened").toHaveLength(0);
    // A live socket made for the client, even one with nothing to send, watches its cache.
    expect(client.getQueryCache().hasListeners(), "a live socket made for the client").toBe(false);
    withFeed((stop) => {
      sockets.latest().open();
      stop();
      expect(liveFeedUp(client), "a socket that holds no event feed").toBe(false);
    });
  });

  test("a listener hears the live feed start again after each gap, with whether Dispatch replayed the gap whole", () => {
    // The reconnect after a lost socket waits the middle of its first attempt's spread: 1 s.
    const random = spyOn(Math, "random").mockReturnValue(0.5);
    const heard: boolean[] = [];
    const stopListening = onLiveFeedBack(client, (replayComplete) => {
      heard.push(replayComplete);
    });
    try {
      withFeed(() => {
        const socket = sockets.latest();
        socket.open();
        const { sub } = socket.subscribed("events");
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: true });
        expect(heard, "the subscription's first start, which follows no gap").toEqual([]);
        // Dispatch ends the feed after its start, and starts the send that follows with the gap
        // replayed in part.
        socket.receive({ type: "ended", sub, reason: "behind" });
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
        expect(heard, "the start after Dispatch ended the feed").toEqual([false]);
        // The socket is lost, and Dispatch starts the feed on the next one with the gap replayed
        // whole.
        socket.drop(1006);
        jest.advanceTimersByTime(1_000);
        const next = sockets.latest();
        expect(next, "the socket opened after the loss").not.toBe(socket);
        next.open();
        next.receive({ type: "events_start", sub, since: "30", replay_complete: true });
        expect(heard, "the start on the next socket").toEqual([false, true]);
      });
    } finally {
      stopListening();
      random.mockRestore();
    }
  });

  test("a listener removed hears the live feed come back no more", () => {
    // The reconnect after a lost socket waits the middle of its first attempt's spread: 1 s.
    const random = spyOn(Math, "random").mockReturnValue(0.5);
    const heard: boolean[] = [];
    const stopListening = onLiveFeedBack(client, (replayComplete) => {
      heard.push(replayComplete);
    });
    try {
      withFeed(() => {
        const socket = sockets.latest();
        socket.open();
        const { sub } = socket.subscribed("events");
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: true });
        socket.receive({ type: "ended", sub, reason: "behind" });
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: true });
        expect(heard, "the start after Dispatch ended the feed").toEqual([true]);

        stopListening();
        socket.drop(1006);
        jest.advanceTimersByTime(1_000);
        const next = sockets.latest();
        next.open();
        next.receive({ type: "events_start", sub, since: "30", replay_complete: true });
        expect(heard, "no start heard once the listener is removed").toEqual([true]);
      });
    } finally {
      stopListening();
      random.mockRestore();
    }
  });

  test("listening for the live feed coming back opens no socket", () => {
    const stopListening = onLiveFeedBack(client, () => undefined);
    try {
      expect(sockets.sockets, "the sockets the page opened").toHaveLength(0);
      // A live socket made for the client, even one with nothing to send, watches its cache.
      expect(client.getQueryCache().hasListeners(), "a live socket made for the client").toBe(
        false
      );
    } finally {
      stopListening();
    }
  });
});

test("the connection pill holds its value through a delta with a new change time", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const shared = liveSocketFor(client);
  const observer = new QueryObserver(client, {
    queryKey: key,
    queryFn: ({ queryKey: k }) => shared.subscribe(k, view),
    meta: { live: true },
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: false,
  });
  const stopObserver = observer.subscribe(() => {});
  let renders = 0;
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const pill = renderHook(
    () => {
      renders += 1;
      return useLiveSocketPill();
    },
    { wrapper }
  );
  try {
    await settle();
    const socket = sockets.latest();
    act(() => socket.open());
    const { sub } = socket.subscribed("timeline");
    act(() => socket.receive(snapshot(sub)));
    expect(pill.result.current).toBe("none");
    const rendered = renders;

    act(() => socket.receive(merged(sub)));
    // The delta moved the change time the freshness row reads, and nothing the pill shows.
    expect(shared.state().changedAt).toBe("2026-10-01T00:01:00Z");
    expect(renders).toBe(rendered);
    expect(pill.result.current).toBe("none");

    act(() => socket.drop(1006));
    expect(pill.result.current).toBe("reconnecting");
  } finally {
    pill.unmount();
    stopObserver();
    shared.close();
    client.clear();
  }
});

// A list view's subscription, its state table. Each row holds a test kind of the
// `credential_requests` or the `inbox` view on the client's one socket, as a page's holder holds it
// (`listViewQuery`), and reads the read it is projected into (`projectedReadQuery`), as a page's
// reader does. Their frames are Dispatch's own (`packages/contracts/fixtures/live`).

const credentialSnapshotFrame = credentialRequestsSnapshot as unknown as DeliveryLiveSnapshot;
const credentialDeltaFrame = credentialRequestsDelta as unknown as DeliveryLiveDelta;
const credentialAfterFrame = credentialRequestsAfter as unknown as DeliveryLiveSnapshot;
const credentialBody = credentialSnapshotFrame.body as CredentialRequestsLiveBody;
const credentialAfter = credentialAfterFrame.body as CredentialRequestsLiveBody;
const inboxSnapshotFrame = inboxSnapshot as unknown as DeliveryLiveSnapshot;
const inboxDeltaFrame = inboxDelta as unknown as DeliveryLiveDelta;
const inboxBody = inboxSnapshotFrame.body as InboxLiveBody;

/** The read a credential test kind's view is projected into (`credentialTestList`). */
type CredentialRead = CredentialPendingResponse | null;

/** The page holding `list`'s view on `queryClient`'s one socket and reading the read it is
 *  projected into; answers the call that lets both go. */
function holdList<L extends LiveListName, R>(list: LiveList<L, R>): () => void {
  const stopView = new QueryObserver(queryClient, listViewQuery(list)).subscribe(() => {});
  const stopRead = new QueryObserver(queryClient, projectedReadQuery(list)).subscribe(() => {});
  return () => {
    stopRead();
    stopView();
  };
}

/** The socket the held views opened, open now. */
async function openedLists(): Promise<FakeLiveSocket> {
  await settle();
  const socket = sockets.latest();
  socket.open();
  return socket;
}

/** Lets each held view go, closes the socket they rode and takes its report off the window. */
function letListsGo(...stops: (() => void)[]): void {
  for (const stop of stops) stop();
  liveSocketFor(queryClient).close();
  window.__dispatchLiveViews = undefined;
}

/** What the socket reports of each list subscription for the browser checks, by kind. */
function listViews(): Record<string, LiveListViewReport> | undefined {
  return window.__dispatchLiveViews?.listViews as Record<string, LiveListViewReport> | undefined;
}

/** Hides or shows the tab, as a browser does: `document.visibilityState`, then
 *  `visibilitychange` on the document. A row that hides it deletes the property in its `finally`. */
function setHidden(hidden: boolean): void {
  if (hidden) {
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  } else {
    Reflect.deleteProperty(document, "visibilityState");
  }
  document.dispatchEvent(new Event("visibilitychange"));
}

/** Dispatch's `frames` reaching `socket`, each as a browser hands one over: in a task of its own,
 *  once the promises the one before settled have run, the read's landing among them. */
async function deliver(socket: FakeLiveSocket, ...frames: LiveServerFrame[]): Promise<void> {
  for (const frame of frames) {
    socket.receive(frame);
    for (let turn = 0; turn < 20; turn += 1) await Promise.resolve();
  }
}

/** The shell's connection pill over `queryClient`'s one socket, drawn. */
function renderPill() {
  return renderHook(() => useLiveSocketPill(), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: queryClient }, children),
  });
}

/** Opens the socket the held credential and inbox views ride, lands a snapshot of each, and has
 *  Dispatch restart under it, with `pill` drawn throughout. Answers the next socket, made but not
 *  yet open, and each view's sub, which the next socket resumes it under. */
async function snapshotsThenLoss(pill: { readonly result: { readonly current: LiveSocketPill } }) {
  await act(async () => settle());
  const first = sockets.latest();
  act(() => first.open());
  const credentialSub = first.subscribed("credential_requests").sub;
  const inboxSub = first.subscribed("inbox").sub;
  await act(async () =>
    deliver(
      first,
      { ...credentialSnapshotFrame, sub: credentialSub },
      { ...inboxSnapshotFrame, sub: inboxSub }
    )
  );
  expect(pill.result.current, "the pill while the first socket carries both views").toBe("none");
  act(() => restart(first));
  expect(pill.result.current, "the pill once the first socket is lost").toBe("reconnecting");
  return { next: sockets.latest(), credentialSub, inboxSub };
}

test("a list snapshot is written to its body key and projected into the read it replaces", async () => {
  const { list } = credentialTestList();
  const stop = holdList(list);
  try {
    const socket = await openedLists();
    const { sub } = socket.subscribed("credential_requests");
    expect(socket.subscribed("credential_requests")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "credential_requests" },
    });

    await deliver(socket, { ...credentialSnapshotFrame, sub });
    expect(queryClient.getQueryData<LiveListBody>(list.bodyQuery.queryKey)).toEqual(credentialBody);
    expect(queryClient.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
      pending: credentialBody.pending,
    });
    expect(listViews()).toEqual({ credential_requests: { seq: 1, rows: 3, projected: 3 } });
  } finally {
    letListsGo(stop);
  }
});

test("a list delta is applied to its body and projected into the read it replaces", async () => {
  const { list } = credentialTestList();
  const stop = holdList(list);
  try {
    const socket = await openedLists();
    const { sub } = socket.subscribed("credential_requests");
    await deliver(socket, { ...credentialSnapshotFrame, sub }, { ...credentialDeltaFrame, sub });
    expect(queryClient.getQueryData<LiveListBody>(list.bodyQuery.queryKey)).toEqual(
      credentialAfter
    );
    expect(queryClient.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
      pending: credentialAfter.pending,
    });
    expect(listViews()).toEqual({ credential_requests: { seq: 2, rows: 4, projected: 4 } });
    expect(socket.subscribes()).toHaveLength(1);
  } finally {
    letListsGo(stop);
  }
});

test("two list subscriptions keep their own seq", async () => {
  jest.useFakeTimers();
  const credentials = credentialTestList();
  const inbox = inboxTestList();
  const stops = [holdList(credentials.list), holdList(inbox.list)];
  try {
    const socket = await openedLists();
    const credentialSub = socket.subscribed("credential_requests").sub;
    const inboxSub = socket.subscribed("inbox").sub;
    await deliver(
      socket,
      { ...credentialSnapshotFrame, sub: credentialSub },
      { ...inboxSnapshotFrame, sub: inboxSub },
      { ...inboxDeltaFrame, sub: inboxSub },
      listDeltaFrame(inboxSub, "3", "asks", { remove: ["7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d"] }),
      { ...credentialDeltaFrame, sub: credentialSub }
    );
    expect(listViews()).toEqual({
      credential_requests: { seq: 2, rows: 4, projected: 4 },
      inbox: { seq: 3, rows: 2, projected: 2 },
    });

    restart(socket);
    const again = sockets.latest();
    again.open();
    expect(again.subscribed("credential_requests")).toMatchObject({
      sub: credentialSub,
      resume: { seq: "2" },
    });
    expect(again.subscribed("inbox")).toMatchObject({ sub: inboxSub, resume: { seq: "3" } });
  } finally {
    letListsGo(...stops);
  }
});

test("a dropped socket resumes each list view with its seq and revs, and reads no route", async () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.25);
  const { list, routeReads } = credentialTestList();
  const stop = holdList(list);
  try {
    const socket = await openedLists();
    const { sub } = socket.subscribed("credential_requests");
    await deliver(socket, { ...credentialSnapshotFrame, sub }, { ...credentialDeltaFrame, sub });

    socket.drop(1006);
    // The first reconnect waits its draw of the 2 s spread, 0.25 of it.
    jest.advanceTimersByTime(500);
    const again = sockets.latest();
    again.open();
    await settle();
    expect(again.subscribed("credential_requests")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "credential_requests" },
      resume: { seq: "2", revs: credentialAfterFrame.revs },
    });
    // The gap costs no read of the route: the resume's one delta brings what moved.
    expect(routeReads()).toBe(0);
    expect(queryClient.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
      pending: credentialAfter.pending,
    });
  } finally {
    random.mockRestore();
    letListsGo(stop);
  }
});

// A handshake answers no read. After a lost socket, the rows a list view holds are not known to be
// current until its resume is answered on the next socket, so the pill stays through the open: a
// frame of another subscription - the event feed's start, another list's delta - answers none of
// it, and the list's own frame does.
test("after a lost socket the pill stays through the next open until each list view that held rows has a frame there", async () => {
  jest.useFakeTimers();
  const credentials = credentialTestList();
  const inbox = inboxTestList();
  const stops = [
    holdList(credentials.list),
    holdList(inbox.list),
    liveSocketFor(queryClient).subscribeEvents(eventFeed().handlers),
  ];
  const pill = renderPill();
  try {
    const { next, credentialSub, inboxSub } = await snapshotsThenLoss(pill);
    act(() => next.open());
    expect(liveSocketFor(queryClient).state().state).toBe("open");
    expect(pill.result.current, "the pill once the next socket opens").toBe("reconnecting");

    await act(async () => {
      startFeed(next);
      await deliver(next, { ...inboxDeltaFrame, sub: inboxSub });
    });
    expect(pill.result.current, "the pill after the feed's start and the inbox's delta").toBe(
      "reconnecting"
    );

    await act(async () => deliver(next, { ...credentialDeltaFrame, sub: credentialSub }));
    expect(pill.result.current, "the pill once both views have a frame").toBe("none");
    expect(queryClient.getQueryData<CredentialRead>(credentials.list.readQuery.queryKey)).toEqual({
      pending: credentialAfter.pending,
    });
  } finally {
    pill.unmount();
    letListsGo(...stops);
  }
});

// A refusal answers a resumed view too: its read fails, which marks its rows not current, so the
// pill has nothing left to mark.
test("after a lost socket a refusal of a list view that held rows ends the pill's wait for it", async () => {
  jest.useFakeTimers();
  const credentials = credentialTestList();
  const inbox = inboxTestList();
  const stops = [
    holdList(credentials.list),
    holdList(inbox.list),
    liveSocketFor(queryClient).subscribeEvents(eventFeed().handlers),
  ];
  const pill = renderPill();
  try {
    const { next, credentialSub, inboxSub } = await snapshotsThenLoss(pill);
    act(() => next.open());
    await act(async () => deliver(next, { ...inboxDeltaFrame, sub: inboxSub }));
    expect(pill.result.current, "the pill while the credential view waits").toBe("reconnecting");

    await act(async () =>
      deliver(
        next,
        errorFrame(
          credentialSub,
          "INTERNAL_ERROR",
          "the viewer of the socket's credential could not be read"
        )
      )
    );
    expect(pill.result.current, "the pill once the credential view is refused").toBe("none");
    expect(queryClient.getQueryState(credentials.list.readQuery.queryKey)?.status).toBe("error");
  } finally {
    pill.unmount();
    letListsGo(...stops);
  }
});

// A view first subscribed while the socket is lost holds no rows of an earlier socket, so it waits
// for no resume: once the view that held rows has its frame, the pill goes, before the new view's
// snapshot comes.
test("a list view first subscribed while the socket is lost does not hold the pill once the next socket opens", async () => {
  jest.useFakeTimers();
  const credentials = credentialTestList();
  const inbox = inboxTestList();
  const stops = [
    holdList(credentials.list),
    liveSocketFor(queryClient).subscribeEvents(eventFeed().handlers),
  ];
  const pill = renderPill();
  try {
    await act(async () => settle());
    const first = sockets.latest();
    act(() => first.open());
    const credentialSub = first.subscribed("credential_requests").sub;
    await act(async () => deliver(first, { ...credentialSnapshotFrame, sub: credentialSub }));
    act(() => restart(first));
    expect(pill.result.current).toBe("reconnecting");

    stops.push(holdList(inbox.list));
    await act(async () => settle());
    const next = sockets.latest();
    act(() => next.open());
    const inboxSubscribe = next.subscribed("inbox");
    expect(inboxSubscribe).not.toHaveProperty("resume");
    expect(pill.result.current, "the pill while the credential view waits").toBe("reconnecting");

    await act(async () => deliver(next, { ...credentialDeltaFrame, sub: credentialSub }));
    expect(pill.result.current, "the pill before the new inbox view's snapshot").toBe("none");
    await act(async () => deliver(next, { ...inboxSnapshotFrame, sub: inboxSubscribe.sub }));
    expect(pill.result.current).toBe("none");
  } finally {
    pill.unmount();
    letListsGo(...stops);
  }
});

// A view whose last reader leaves while its resume waits holds no rows anyone reads: the pill goes,
// with the socket still open for the event feed and the other view.
test("after a lost socket a list view that held rows and is let go ends the pill's wait for it", async () => {
  jest.useFakeTimers();
  const credentials = credentialTestList();
  const inbox = inboxTestList();
  const stopCredentials = holdList(credentials.list);
  const stops = [
    holdList(inbox.list),
    liveSocketFor(queryClient).subscribeEvents(eventFeed().handlers),
  ];
  const pill = renderPill();
  try {
    const { next, inboxSub } = await snapshotsThenLoss(pill);
    act(() => next.open());
    await act(async () => deliver(next, { ...inboxDeltaFrame, sub: inboxSub }));
    expect(pill.result.current, "the pill while the credential view waits").toBe("reconnecting");

    await act(async () => {
      stopCredentials();
      await settle();
    });
    expect(next.unsubscribes()).toHaveLength(1);
    expect(pill.result.current, "the pill once the credential view is let go").toBe("none");
    expect(liveSocketFor(queryClient).state().state).toBe("open");
  } finally {
    pill.unmount();
    letListsGo(stopCredentials, ...stops);
  }
});

// A socket lost again before the views' resumes are answered answers none of them: the next open
// waits for each view again, the one whose delta landed on the socket since lost among them.
test("a socket lost again before the list views answer starts the pill's wait again at the next open", async () => {
  jest.useFakeTimers();
  const credentials = credentialTestList();
  const inbox = inboxTestList();
  const stops = [
    holdList(credentials.list),
    holdList(inbox.list),
    liveSocketFor(queryClient).subscribeEvents(eventFeed().handlers),
  ];
  const pill = renderPill();
  try {
    const { next, credentialSub, inboxSub } = await snapshotsThenLoss(pill);
    act(() => next.open());
    await act(async () => deliver(next, { ...inboxDeltaFrame, sub: inboxSub }));
    act(() => restart(next));
    const third = sockets.latest();
    act(() => third.open());
    expect(third.subscribed("inbox")).toMatchObject({ sub: inboxSub, resume: { seq: "2" } });
    expect(pill.result.current, "the pill once the third socket opens").toBe("reconnecting");

    await act(async () => deliver(third, { ...credentialDeltaFrame, sub: credentialSub }));
    expect(pill.result.current, "the pill while the inbox view waits again").toBe("reconnecting");
    await act(async () =>
      deliver(
        third,
        listDeltaFrame(inboxSub, "3", "asks", { remove: ["7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d"] })
      )
    );
    expect(pill.result.current, "the pill once both views have a frame there").toBe("none");
  } finally {
    pill.unmount();
    letListsGo(...stops);
  }
});

test("a tab hidden 10 s and shown again sends nothing", async () => {
  jest.useFakeTimers();
  const { list } = credentialTestList();
  const stop = holdList(list);
  try {
    const socket = await openedLists();
    await deliver(socket, {
      ...credentialSnapshotFrame,
      sub: socket.subscribed("credential_requests").sub,
    });
    const sent = socket.sent.length;

    setHidden(true);
    jest.advanceTimersByTime(10_000);
    setHidden(false);
    // Past the 15 s a hidden tab waits before it lets its views go.
    jest.advanceTimersByTime(10_000);
    expect(socket.sent.slice(sent)).toEqual([]);
    expect(sockets.sockets).toHaveLength(1);
  } finally {
    letListsGo(stop);
    Reflect.deleteProperty(document, "visibilityState");
  }
});

test("a tab hidden 15 s unsubscribes each list view and keeps its rows", async () => {
  jest.useFakeTimers();
  const credentials = credentialTestList();
  const inbox = inboxTestList();
  const stops = [holdList(credentials.list), holdList(inbox.list)];
  const shared = liveSocketFor(queryClient);
  stops.push(
    shared.subscribeEvents(eventFeed().handlers),
    shared.subscribeAgent(SESSION_A, agentView().handlers)
  );
  try {
    const socket = await openedLists();
    const credentialSub = socket.subscribed("credential_requests").sub;
    const inboxSub = socket.subscribed("inbox").sub;
    await deliver(
      socket,
      { ...credentialSnapshotFrame, sub: credentialSub },
      { ...inboxSnapshotFrame, sub: inboxSub }
    );

    setHidden(true);
    jest.advanceTimersByTime(14_999);
    expect(socket.unsubscribes()).toEqual([]);
    jest.advanceTimersByTime(1);
    // The list views go; the event feed and the agent view keep today's rule and stay.
    expect(
      socket
        .unsubscribes()
        .map((frame) => frame.sub)
        .sort()
    ).toEqual([credentialSub, inboxSub].sort());
    // Each keeps its body, the read it projects and what the socket reports of it.
    expect(queryClient.getQueryData<LiveListBody>(credentials.list.bodyQuery.queryKey)).toEqual(
      credentialBody
    );
    expect(queryClient.getQueryData<CredentialRead>(credentials.list.readQuery.queryKey)).toEqual({
      pending: credentialBody.pending,
    });
    expect(queryClient.getQueryData<InboxRow[]>(inbox.list.readQuery.queryKey)).toEqual(
      inboxBody.asks
    );
    expect(listViews()).toEqual({
      credential_requests: { seq: 1, rows: 3, projected: 3 },
      inbox: { seq: 1, rows: 3, projected: 3 },
    });
  } finally {
    letListsGo(...stops);
    Reflect.deleteProperty(document, "visibilityState");
  }
});

test("a tab shown after its list views went subscribes each again with its resume", async () => {
  jest.useFakeTimers();
  const credentials = credentialTestList();
  const inbox = inboxTestList();
  const stops = [holdList(credentials.list), holdList(inbox.list)];
  stops.push(liveSocketFor(queryClient).subscribeEvents(eventFeed().handlers));
  try {
    const socket = await openedLists();
    const credentialSub = socket.subscribed("credential_requests").sub;
    const inboxSub = socket.subscribed("inbox").sub;
    await deliver(
      socket,
      { ...credentialSnapshotFrame, sub: credentialSub },
      { ...credentialDeltaFrame, sub: credentialSub },
      { ...inboxSnapshotFrame, sub: inboxSub }
    );
    setHidden(true);
    jest.advanceTimersByTime(15_000);

    setHidden(false);
    const credentialsAgain = socket.subscribed("credential_requests");
    const inboxAgain = socket.subscribed("inbox");
    expect(credentialsAgain).toEqual({
      type: "subscribe",
      sub: credentialsAgain.sub,
      view: { kind: "credential_requests" },
      resume: { seq: "2", revs: credentialAfterFrame.revs },
    });
    expect(inboxAgain).toEqual({
      type: "subscribe",
      sub: inboxAgain.sub,
      view: { kind: "inbox" },
      resume: { seq: "1", revs: inboxSnapshotFrame.revs },
    });
    // Each under a subscription of its own, so a late frame of the one let go is told apart.
    expect([credentialsAgain.sub, inboxAgain.sub]).not.toContain(credentialSub);
    expect([credentialsAgain.sub, inboxAgain.sub]).not.toContain(inboxSub);
    // The event feed was never let go, so it is not sent again.
    expect(socket.subscribes().filter((frame) => frame.view.kind === "events")).toHaveLength(1);
  } finally {
    letListsGo(...stops);
    Reflect.deleteProperty(document, "visibilityState");
  }
});

test("a frame of a list view the tab let go is dropped", async () => {
  jest.useFakeTimers();
  const { list } = credentialTestList();
  const stop = holdList(list);
  try {
    const socket = await openedLists();
    const { sub } = socket.subscribed("credential_requests");
    await deliver(socket, { ...credentialSnapshotFrame, sub });
    setHidden(true);
    jest.advanceTimersByTime(15_000);

    // A delta Dispatch sent before it read the unsubscribe.
    await deliver(socket, { ...credentialDeltaFrame, sub });
    expect(queryClient.getQueryData<LiveListBody>(list.bodyQuery.queryKey)).toEqual(credentialBody);
    expect(queryClient.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
      pending: credentialBody.pending,
    });

    // Shown again, the view is subscribed under a new sub, and the old one's frame is still not
    // the view's.
    setHidden(false);
    const again = socket.subscribed("credential_requests").sub;
    await deliver(socket, { ...credentialDeltaFrame, sub });
    expect(queryClient.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
      pending: credentialBody.pending,
    });
    // The resume's answer is.
    await deliver(socket, { ...credentialDeltaFrame, sub: again });
    expect(queryClient.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
      pending: credentialAfter.pending,
    });
  } finally {
    letListsGo(stop);
    Reflect.deleteProperty(document, "visibilityState");
  }
});

// A process of an older build refuses a list view it does not serve with INVALID_FRAME. The socket
// stays open for the rest; the page reads the route the view replaces once in its place for each
// run of such refusals in a row, and the next socket, however it comes, sends the view again.
test("INVALID_FRAME reads the route once for a run of refusals in a row", async () => {
  jest.useFakeTimers();
  // Each reconnect waits its draw of its delay: 1,250 ms of the first's 2 s spread.
  const random = spyOn(Math, "random").mockReturnValue(0.625);
  const route = { pending: credentialAfter.pending };
  const { list, routeReads } = credentialTestList(route);
  const stop = holdList(list);
  try {
    const socket = await openedLists();
    const { sub } = socket.subscribed("credential_requests");
    await deliver(socket, { ...credentialSnapshotFrame, sub });

    await deliver(
      socket,
      errorFrame(sub, "INVALID_FRAME", "view kind credential_requests is unknown")
    );
    expect(socket.closedWith).toBeUndefined();
    expect(routeReads()).toBe(1);
    expect(
      queryClient.getQueryState<CredentialRead>(list.readQuery.queryKey),
      "the read after the refusal"
    ).toMatchObject({ data: route, status: "error" });

    // The socket is lost, and the next one reaches another process of the older build.
    socket.drop(1006);
    jest.advanceTimersByTime(1_250);
    const second = sockets.latest();
    second.open();
    expect(second.subscribed("credential_requests")).toMatchObject({ sub, resume: { seq: "1" } });
    await deliver(
      second,
      errorFrame(sub, "INVALID_FRAME", "view kind credential_requests is unknown")
    );
    expect(second.closedWith).toBeUndefined();
    expect(routeReads(), "route reads in one run of refusals").toBe(1);
  } finally {
    random.mockRestore();
    letListsGo(stop);
  }
});

/** A page an older build serves only in part: the credential requests' and the Inbox's views held
 *  on the client's one socket beside a delivery view and the event feed. `refused` opens the
 *  socket, where Dispatch answers the delivery view and starts the feed, and the process refuses
 *  both list views (`INVALID_FRAME`), as one of an older build that serves no list view does. */
function olderBuildPage() {
  const route = { pending: credentialAfter.pending };
  const credentials = credentialTestList(route);
  const inbox = inboxTestList([...inboxBody.asks]);
  const shared = liveSocketFor(queryClient);
  const feed = eventFeed();
  const delivery = new QueryObserver(queryClient, {
    queryKey: key,
    queryFn: ({ queryKey: k }) => shared.subscribe(k, view),
    meta: { live: true },
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: 0,
    retry: false,
  });
  const stops = [
    holdList(credentials.list),
    holdList(inbox.list),
    delivery.subscribe(() => {}),
    shared.subscribeEvents(feed.handlers),
  ];
  /** The read each list view is projected into, as its query holds it now. */
  const reads = () => ({
    credentials: queryClient.getQueryState<CredentialRead>(credentials.list.readQuery.queryKey),
    inbox: queryClient.getQueryState<InboxRow[]>(inbox.list.readQuery.queryKey),
  });
  /** The process refuses each list view `socket` carries now. */
  const refuse = (socket: FakeLiveSocket) =>
    deliver(
      socket,
      errorFrame(
        socket.subscribed("credential_requests").sub,
        "INVALID_FRAME",
        "view kind credential_requests is unknown"
      ),
      errorFrame(socket.subscribed("inbox").sub, "INVALID_FRAME", "view kind inbox is unknown")
    );
  return {
    route,
    feed,
    delivery,
    shared,
    stops,
    reads,
    refuse,
    routeReads: () => [credentials.routeReads(), inbox.routeReads()],
    /** How many subscribes of a list view `socket` carried. */
    listSubscribes(socket: FakeLiveSocket): number {
      const kinds = socket.subscribes().map((frame) => frame.view.kind);
      return kinds.filter((kind) => kind === "credential_requests" || kind === "inbox").length;
    },
    async refused(): Promise<FakeLiveSocket> {
      const socket = await openedLists();
      await deliver(socket, snapshot(socket.subscribed("timeline").sub));
      startFeed(socket, "10");
      await refuse(socket);
      return socket;
    },
  };
}

// An older build serves no list view, so it refuses each one the page sent. The socket stays open,
// and the views Dispatch takes on it stay current: the delivery view and the event feed. Each
// refused view reads its route once, and its rows are the read's failure, not current.
test("INVALID_FRAME of two list views keeps the socket, whose event feed and delivery view stay current, and reads each view's route once", async () => {
  jest.useFakeTimers();
  const page = olderBuildPage();
  try {
    const socket = await page.refused();
    expect(socket.closedWith, "the close code of the refusing socket").toBeUndefined();
    expect(sockets.sockets).toHaveLength(1);
    expect(page.shared.state().state).toBe("open");
    expect(page.routeReads(), "route reads of the two views").toEqual([1, 1]);
    const { credentials, inbox } = page.reads();
    expect(credentials?.data, "the credential requests' rows").toEqual(page.route);
    expect(credentials?.status).toBe("error");
    expect(credentials?.error).toMatchObject({ status: 400, code: "INVALID_FRAME" });
    expect(inbox?.data, "the Inbox's rows").toEqual(inboxBody.asks);
    expect(inbox?.status).toBe("error");
    expect(inbox?.error).toMatchObject({ status: 400, code: "INVALID_FRAME" });

    // The event feed and the delivery view take their frames on the same socket.
    const event = { id: 11, type: "issue.updated" } as unknown as LiveEventFrame["event"];
    await deliver(
      socket,
      { type: "event", sub: socket.subscribed("events").sub, id: "11", event },
      merged(socket.subscribed("timeline").sub)
    );
    expect(page.feed.events).toEqual([{ id: "11", event }]);
    expect(queryClient.getQueryData<DeliveryTimelineWithMeasures>(key)?.prs).toEqual([pr]);
    expect(page.delivery.getCurrentResult().status).toBe("success");
    expect(page.shared.state().changedAt).toBe("2026-10-01T00:01:00Z");
    expect(page.listSubscribes(socket), "list views sent on the refusing socket").toBe(2);
    expect(page.routeReads()).toEqual([1, 1]);
  } finally {
    letListsGo(...page.stops);
  }
});

// A refused list view rides that socket no more: no timer sends it, and neither does the tab's
// resume when it shows after letting its views go. The next socket sends it; a refusal there is
// the same run and reads nothing, and the snapshot of a socket that serves it restores it.
test("a list view refused with INVALID_FRAME is not sent again on its socket, even when a hidden tab shows, and the next socket sends it", async () => {
  jest.useFakeTimers();
  const page = olderBuildPage();
  try {
    const socket = await page.refused();
    const sent = socket.subscribes().length;

    // The tab is hidden long enough to let its list views go, and shows again.
    setHidden(true);
    jest.advanceTimersByTime(15_000);
    expect(socket.unsubscribes(), "list views the hidden tab let go").toHaveLength(2);
    setHidden(false);
    // A minute passes, the server's heartbeat keeping the socket open.
    for (let at = 15_000; at <= 60_000; at += 15_000) {
      jest.advanceTimersByTime(15_000);
      socket.receive({ type: "heartbeat" });
      await settle();
    }
    expect(socket.subscribes().slice(sent), "subscribes after the refusals").toEqual([]);
    expect(sockets.sockets).toHaveLength(1);
    expect(socket.closedWith).toBeUndefined();
    expect(page.routeReads()).toEqual([1, 1]);

    // The next socket sends both views, and reaches another process of the older build: the same
    // run of refusals, which reads no route and closes nothing.
    restart(socket);
    const second = sockets.latest();
    second.open();
    expect(page.listSubscribes(second)).toBe(2);
    await page.refuse(second);
    expect(second.closedWith).toBeUndefined();
    expect(page.routeReads(), "route reads in one run of refusals").toEqual([1, 1]);
    expect(page.reads().credentials?.status).toBe("error");
    expect(page.reads().inbox?.status).toBe("error");

    // The socket after it reaches a process that serves the views: their snapshots restore them.
    restart(second);
    const served = sockets.latest();
    served.open();
    expect(
      page.listSubscribes(second),
      "list views sent on the refusing socket, none sent again"
    ).toBe(2);
    await deliver(
      served,
      { ...credentialSnapshotFrame, sub: served.subscribed("credential_requests").sub },
      { ...inboxSnapshotFrame, sub: served.subscribed("inbox").sub }
    );
    const { credentials, inbox } = page.reads();
    expect(credentials?.status).toBe("success");
    expect(credentials?.data).toEqual({ pending: credentialBody.pending });
    expect(inbox?.status).toBe("success");
    expect(inbox?.data).toEqual(inboxBody.asks);
    expect(page.routeReads()).toEqual([1, 1]);
  } finally {
    letListsGo(...page.stops);
    Reflect.deleteProperty(document, "visibilityState");
  }
});

test("a list view Dispatch takes after its refusals ends their run", async () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.625);
  const { list, routeReads } = credentialTestList();
  const stop = holdList(list);
  try {
    const socket = await openedLists();
    const { sub } = socket.subscribed("credential_requests");
    await deliver(
      socket,
      { ...credentialSnapshotFrame, sub },
      errorFrame(sub, "INVALID_FRAME", "view kind credential_requests is unknown")
    );
    expect(routeReads()).toBe(1);

    // The socket is lost, and the next one reaches a process that serves the view: its resume's
    // answer lands, over the route's.
    socket.drop(1006);
    jest.advanceTimersByTime(1_250);
    const served = sockets.latest();
    served.open();
    await deliver(served, { ...credentialDeltaFrame, sub });
    expect(queryClient.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
      pending: credentialAfter.pending,
    });
    expect(routeReads()).toBe(1);

    // A refusal after that is the first of another run.
    served.drop(1006);
    jest.advanceTimersByTime(1_250);
    const refusing = sockets.latest();
    refusing.open();
    await deliver(
      refusing,
      errorFrame(sub, "INVALID_FRAME", "view kind credential_requests is unknown")
    );
    expect(routeReads(), "route reads in two runs of refusals").toBe(2);
  } finally {
    random.mockRestore();
    letListsGo(stop);
  }
});

test("OAUTH_SCOPE_REQUIRED fails a list view with a 403 and never subscribes it again", async () => {
  jest.useFakeTimers();
  const { list } = credentialTestList();
  const stop = holdList(list);
  // The event feed keeps the socket open once the refused view is let go.
  const stopFeed = liveSocketFor(queryClient).subscribeEvents(eventFeed().handlers);
  try {
    const socket = await openedLists();
    const { sub } = socket.subscribed("credential_requests");
    await deliver(
      socket,
      errorFrame(sub, "OAUTH_SCOPE_REQUIRED", "this view needs a credential with the person scope")
    );
    const failure = queryClient.getQueryState(list.bodyQuery.queryKey)?.error;
    expect(failure).toBeInstanceOf(ApiError);
    expect(failure).toMatchObject({ status: 403, code: "OAUTH_SCOPE_REQUIRED" });
    expect(isRetryableQueryError(failure)).toBe(false);
    expect(queryClient.getQueryState(list.readQuery.queryKey)?.error).toMatchObject({
      status: 403,
      code: "OAUTH_SCOPE_REQUIRED",
    });
    expect(socket.closedWith).toBeUndefined();

    // The next socket subscribes the event feed alone.
    restart(socket);
    const again = sockets.latest();
    again.open();
    const kinds = () => again.subscribes().map((frame) => frame.view.kind);
    expect(kinds()).toEqual(["events"]);
    // A page that asks for the view again is refused at once, and nothing is sent.
    await expect(queryClient.fetchQuery(listViewQuery(list))).rejects.toMatchObject({
      status: 403,
      code: "OAUTH_SCOPE_REQUIRED",
    });
    await settle();
    expect(kinds()).toEqual(["events"]);
  } finally {
    letListsGo(stop, stopFeed);
  }
});

test("a list frame leaves the change time as it was", async () => {
  const shared = liveSocketFor(queryClient);
  const delivery = new QueryObserver(queryClient, {
    queryKey: key,
    queryFn: ({ queryKey: k }) => shared.subscribe(k, view),
    meta: { live: true },
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: 0,
    retry: false,
  });
  const stopDelivery = delivery.subscribe(() => {});
  const { list } = credentialTestList();
  const stop = holdList(list);
  try {
    const socket = await openedLists();
    const { sub } = socket.subscribed("credential_requests");
    // A list view's seq counts its own frames, and its `changed_at` is null: it reads no change
    // log.
    await deliver(
      socket,
      snapshot(socket.subscribed("timeline").sub, "1", "2026-10-01T00:00:00Z"),
      listSnapshotFrame(sub, credentialBody),
      { ...credentialDeltaFrame, sub }
    );
    expect(shared.state().changedAt).toBe("2026-10-01T00:00:00Z");
    expect(shared.state().verdict).toBeNull();
  } finally {
    letListsGo(stop, stopDelivery);
  }
});

// Dispatch that cannot answer a list view it serves - the reader's viewer not read - refuses it
// with another code and holds nothing of it. The page reads the route once and repeats no request
// on a timer: the next socket subscribes the view again, and that snapshot restores it.
test("a list subscribe refused with INTERNAL_ERROR reads its route once and waits, not current, for the next socket", async () => {
  jest.useFakeTimers();
  const route = { pending: credentialAfter.pending };
  const { list, routeReads } = credentialTestList(route);
  const stop = holdList(list);
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client: queryClient }, children);
  const answered = renderHook(() => useLiveAnswered(list.readQuery.queryKey), { wrapper });
  const read = () => queryClient.getQueryState<CredentialRead>(list.readQuery.queryKey);
  try {
    const socket = await openedLists();
    const { sub } = socket.subscribed("credential_requests");
    const sent = socket.subscribes().length;
    await act(async () => {
      await deliver(
        socket,
        errorFrame(sub, "INTERNAL_ERROR", "the viewer of the socket's credential could not be read")
      );
    });
    // A minute passes, the server's heartbeat keeping the socket open: nothing sends the view or
    // reads its route again.
    for (let at = 15_000; at <= 60_000; at += 15_000) {
      jest.advanceTimersByTime(15_000);
      socket.receive({ type: "heartbeat" });
      await act(async () => settle());
      expect(socket.subscribes(), `subscribes ${at / 1_000} s after the refusal`).toHaveLength(
        sent
      );
    }
    expect(routeReads(), "route reads in the minute after the refusal").toBe(1);
    // The route read answers the view's hold, in a read that fails, keeping its rows: not current.
    expect(read()?.data, "the read's rows").toEqual(route);
    expect(read()?.status, "the read's state").toBe("error");
    expect(read()?.error).toMatchObject({ status: 500, code: "INTERNAL_ERROR" });
    expect(answered.result.current, "the hold has its answer").toBe(true);
    expect(sockets.sockets).toHaveLength(1);
    expect(socket.closedWith).toBeUndefined();

    // The next socket subscribes the view again, and its snapshot restores it.
    restart(socket);
    const again = sockets.latest();
    again.open();
    expect(again.subscribed("credential_requests")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "credential_requests" },
    });
    await act(async () => {
      await deliver(again, { ...credentialSnapshotFrame, sub });
    });
    expect(read()?.data).toEqual({ pending: credentialBody.pending });
    expect(read()?.status).toBe("success");
    expect(answered.result.current, "the hold has its answer").toBe(true);
    expect(routeReads()).toBe(1);
  } finally {
    answered.unmount();
    letListsGo(stop);
  }
});

// A refusal on the next socket, before any frame of the view, is the same run of refusals, whatever
// its code: it reads no route. A frame ends the run, and a refusal after it reads the route again.
test("a list view refused with INTERNAL_ERROR again on the next socket reads no route until a frame ends the run", async () => {
  jest.useFakeTimers();
  const route = { pending: credentialAfter.pending };
  const { list, routeReads } = credentialTestList(route);
  const stop = holdList(list);
  /** Dispatch refuses the view `socket` carries: it could not read the reader's viewer. */
  const refuse = (socket: FakeLiveSocket) =>
    deliver(
      socket,
      errorFrame(
        socket.subscribed("credential_requests").sub,
        "INTERNAL_ERROR",
        "the viewer of the socket's credential could not be read"
      )
    );
  const read = () => queryClient.getQueryState<CredentialRead>(list.readQuery.queryKey);
  try {
    const socket = await openedLists();
    await refuse(socket);
    expect(routeReads()).toBe(1);

    restart(socket);
    const second = sockets.latest();
    second.open();
    await refuse(second);
    expect(routeReads(), "route reads in one run of refusals").toBe(1);
    expect(read(), "the read after the second refusal").toMatchObject({
      data: route,
      error: { status: 500, code: "INTERNAL_ERROR" },
      status: "error",
    });

    // The socket after it serves the view: its snapshot ends the run.
    restart(second);
    const served = sockets.latest();
    served.open();
    await deliver(served, {
      ...credentialSnapshotFrame,
      sub: served.subscribed("credential_requests").sub,
    });
    expect(read()).toMatchObject({ data: { pending: credentialBody.pending }, status: "success" });

    restart(served);
    const refusing = sockets.latest();
    refusing.open();
    await refuse(refusing);
    expect(routeReads(), "route reads in two runs of refusals").toBe(2);
  } finally {
    letListsGo(stop);
  }
});

// Dispatch that cannot judge a reader's access again after it changed drops that reader's view.
test("an ended list view is subscribed again at once with its resume", async () => {
  const { list, routeReads } = credentialTestList();
  const stop = holdList(list);
  try {
    const socket = await openedLists();
    const { sub } = socket.subscribed("credential_requests");
    await deliver(socket, { ...credentialSnapshotFrame, sub });
    const before = socket.subscribes().length;

    await deliver(socket, { type: "ended", sub, reason: "dropped" });
    expect(socket.subscribes().slice(before)).toEqual([
      {
        type: "subscribe",
        sub,
        view: { kind: "credential_requests" },
        resume: { seq: "1", revs: credentialSnapshotFrame.revs },
      },
    ]);
    expect(socket.closedWith).toBeUndefined();
    await deliver(socket, { ...credentialDeltaFrame, sub });
    expect(queryClient.getQueryData<CredentialRead>(list.readQuery.queryKey)).toEqual({
      pending: credentialAfter.pending,
    });
    expect(routeReads()).toBe(0);
  } finally {
    letListsGo(stop);
  }
});

// The harness's Dispatch (`serveListViews`) answers a resume as Dispatch's list hub does, for
// every kind: one delta of the rows whose revision differs from those the page holds.
test("a served list view answers a resume with only the rows that differ", async () => {
  jest.useFakeTimers();
  const views = serveListViews();
  const asks = [...inboxBody.asks];
  const requests = [...(credentialBody.pending ?? [])];
  views.inbox.serve(asks);
  views.credentials.serve(requests);
  const credentials = credentialTestList();
  const inbox = inboxTestList();
  const stops = [holdList(credentials.list), holdList(inbox.list)];
  try {
    const socket = await openedLists();
    await settle();
    const changedAsk = { ...asks[1], question: "Which region takes the replica second?" };
    const changedRequest = { ...requests[1], reason: "push the release branch" };
    views.inbox.serve(asks.map((ask) => (ask.id === changedAsk.id ? changedAsk : ask)));
    views.credentials.serve(
      requests.map((request) =>
        request.record_id === changedRequest.record_id ? changedRequest : request
      )
    );

    restart(socket);
    const again = sockets.latest();
    const received = spyOn(again, "receive");
    again.open();
    const answer = (kind: "inbox" | "credential_requests") =>
      received.mock.calls
        .map(([frame]) => frame)
        .find((frame) => frame.type === "delta" && frame.sub === again.subscribed(kind).sub);
    expect(answer("inbox")).toMatchObject({
      items: { asks: { upsert: [changedAsk], remove: [] } },
    });
    expect(answer("credential_requests")).toMatchObject({
      items: { pending: { upsert: [changedRequest], remove: [] } },
    });
  } finally {
    letListsGo(...stops);
  }
});
