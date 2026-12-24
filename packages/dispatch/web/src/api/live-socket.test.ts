import * as bunTest from "bun:test";
import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import { LIVE_SOCKET_BUILD_RETIRED_CLOSE } from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { realClock } from "../__tests__/fake-clock";
import {
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
} from "../__tests__/live-socket-harness";
import { runningPage } from "../__tests__/running-page";
import type { SocketRoundTrip } from "../lib/timing-contract";
import { ApiError, isDeliveryNotConfigured } from "./client";
import { type ReloadReason, subscribeReload } from "./event-compatibility";
import {
  createLiveSocket,
  LIVE_SOCKET_STUCK_MS,
  liveFeedUp,
  liveSocketFor,
  onLiveFeedBack,
  RECONNECT_SPREAD_MS,
  reconnectDelayMs,
  useLiveSocketPill,
} from "./live-socket";
import type {
  AgentHandlers,
  BacklinkCountHandlers,
  EventsHandlers,
  LiveSocket,
  LiveSocketState,
} from "./live-socket-types";
import { refreshQueries } from "./query-refresh";
import type {
  DeliveryLiveBody,
  DeliveryLiveDelta,
  DeliveryLiveRevs,
  DeliveryLiveSnapshot,
  DeliveryLiveView,
  DeliveryPR,
  DeliveryTimelineWithMeasures,
  LiveEventFrame,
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
  sockets = installFakeLiveSockets();
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  live = createLiveSocket(queryClient);
});

afterEach(() => {
  live.close();
  queryClient.clear();
  sockets.restore();
  if (jest.isFakeTimers()) realClock();
});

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

function observe(liveView = view, queryKey: readonly unknown[] = key) {
  const observer = liveObserver(liveView, queryKey);
  const unsubscribe = observer.subscribe(() => {});
  return { observer, unsubscribe };
}

async function settle() {
  for (let i = 0; i < 5; i += 1) await Promise.resolve();
}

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
    expect(socket.url).toBe(`${protocol}//${window.location.host}/ws/live`);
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
    expect(data?.window).toBe(before?.window);
    expect(queryClient.getQueryState(key)?.dataUpdateCount).toBe((fetches ?? 0) + 1);
    expect(queryClient.getQueryState(key)?.fetchStatus).toBe("idle");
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
    socket.drop(1006);
    jest.advanceTimersByTime(500);
    expect(sockets.sockets).toHaveLength(2);
    const again = sockets.latest();
    again.open();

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

test("an INVALID_FRAME for a subscription the page holds opens a new socket", async () => {
  jest.useFakeTimers();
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
    expect(queryClient.getQueryData<DeliveryTimelineWithMeasures>(key)).toEqual(body);
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(1_249);
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(1);
    expect(sockets.sockets).toHaveLength(2);

    const again = sockets.latest();
    again.open();
    expect(again.subscribed("timeline")).toMatchObject({ sub });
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
  socket.receive(merged(sub));
  expect(queryClient.getQueryData<DeliveryTimelineWithMeasures>(key)?.prs).toEqual([]);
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

    for (const at of [15_000, 30_000, 45_000, 60_000]) {
      jest.setSystemTime(start + at);
      socket.receive({ type: "heartbeat" });
    }
    jest.setSystemTime(start + 70_000);
    document.dispatchEvent(new Event("visibilitychange"));
    expect(socket.closedWith).toBeUndefined();
    expect(sockets.sockets).toHaveLength(1);
    expect(queryClient.getQueryData<DeliveryTimelineWithMeasures>(key)).toEqual(body);
    expect(live.state().changedAt).toBe("2026-10-01T00:00:00Z");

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
    expect(queryClient.getQueryState(key)?.fetchStatus).toBe("fetching");
    expect(queryClient.getQueryState(key)?.isInvalidated).toBe(false);
    expect(subscribed).toHaveLength(1);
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

function startFeed(socket: FakeLiveSocket, since = "0", replayComplete = false) {
  socket.receive({
    type: "events_start",
    sub: socket.subscribed("events").sub,
    since,
    replay_complete: replayComplete,
  });
}

const RESTART_DRAW = 0.01;

function restart(socket: FakeLiveSocket): void {
  const random = spyOn(Math, "random").mockReturnValue(RESTART_DRAW);
  try {
    socket.drop(1012);
    jest.advanceTimersByTime(Math.ceil(RESTART_DRAW * RECONNECT_SPREAD_MS));
  } finally {
    random.mockRestore();
  }
}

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

function agentSubscription(socket: FakeLiveSocket, id: string) {
  const frame = socket
    .subscribes()
    .filter((sent) => sent.view.kind === "agent" && sent.view.session_id === id)
    .at(-1);
  if (frame === undefined) throw new Error(`no agent subscription for ${id} was sent`);
  return frame;
}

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

test("the socket names the page's entry chunk in its address", async () => {
  const script = runningPage("/assets/index-current.js");
  const stop = live.subscribeEvents(eventFeed().handlers);
  try {
    const address = new URL(sockets.latest().url);
    expect(address.pathname).toBe("/ws/live");
    expect(address.searchParams.get("web_build")).toBe("/assets/index-current.js");
  } finally {
    stop();
    script.remove();
  }
});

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
    startFeed(socket, "9");
    expect(feed.gaps).toEqual([false, true]);

    socket.receive({ type: "ended", sub: agentSub, reason: "dropped" });
    expect(socket.subscribes().slice(before + 1)).toEqual([
      { type: "subscribe", sub: agentSub, view: { kind: "agent", session_id: SESSION_A } },
    ]);
    expect(sockets.sockets).toHaveLength(1);
    expect(socket.closedWith).toBeUndefined();
    expect(live.state().state).toBe("open");
  } finally {
    stopAgent();
    stopFeed();
    unsubscribe();
  }
});

test("an agent view's ended frame calls onEnded before its subscribe is sent again", async () => {
  const { unsubscribe } = observe();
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
    jest.advanceTimersByTime(45_000);
    expect(socket.closedWith).toBeUndefined();
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(15_000);
    expect(socket.closedWith).toBe(4000);
    expect(sockets.sockets).toHaveLength(2);
    sockets.latest().open();
    startFeed(sockets.latest());
    expect(feed.gaps).toEqual([false, true]);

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

    restart(socket);
    sockets.latest().open();
    const subscribedKinds = () =>
      sockets
        .latest()
        .subscribes()
        .map((frame) => frame.view.kind);
    expect(subscribedKinds()).toEqual(["events"]);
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

/** An issue's backlink count notice as a page keeps one: `counts` holds the count each frame
 *  Dispatch sent it carried, as the handler was given it, one entry a frame, and `refusals` holds
 *  each error frame it was refused with. */
function backlinkCountView() {
  const counts: (number | null | undefined)[] = [];
  const refusals: { code: string; message: string }[] = [];
  return {
    counts,
    refusals,
    handlers: {
      onFrame: (count: number | null | undefined) => {
        counts.push(count);
      },
      onRefused: (code: string, message: string) => {
        refusals.push({ code, message });
      },
    } satisfies BacklinkCountHandlers,
  };
}

/** The subscribe frame `socket` sent last for `issue`'s backlink count view. */
function backlinkSubscription(socket: FakeLiveSocket, issue: string) {
  const frame = socket
    .subscribes()
    .filter((sent) => sent.view.kind === "backlink_count" && sent.view.issue === issue)
    .at(-1);
  if (frame === undefined) throw new Error(`no backlink_count subscription for ${issue} was sent`);
  return frame;
}

test("a backlink_count frame calls its subscription's handler", () => {
  const first = backlinkCountView();
  const second = backlinkCountView();
  const stopFeed = live.subscribeEvents(eventFeed().handlers);
  const stopFirst = live.subscribeBacklinkCount("ACME-1", first.handlers);
  const stopSecond = live.subscribeBacklinkCount("ACME-2", second.handlers);
  try {
    const socket = sockets.latest();
    socket.open();
    const one = backlinkSubscription(socket, "ACME-1");
    const two = backlinkSubscription(socket, "ACME-2");
    // The view names its issue and nothing else, and takes no resume: Dispatch sends the first
    // frame of each subscription at once.
    expect(one.view).toEqual({ kind: "backlink_count", issue: "ACME-1" });
    expect(one).not.toHaveProperty("resume");
    expect(one.sub).not.toBe(two.sub);

    // Each frame reaches its own subscription's handler with its count as Dispatch sent it: a
    // subscription's first frame carries the reader's stored count, a number or null for none, and
    // a notice carries none, on which the page reads the issue again for the number.
    socket.receive({ type: "backlink_count", sub: one.sub, issue: "ACME-1", count: 3 });
    expect([first.counts.length, second.counts.length]).toEqual([1, 0]);
    socket.receive({ type: "backlink_count", sub: one.sub, issue: "ACME-1" });
    socket.receive({ type: "backlink_count", sub: two.sub, issue: "ACME-2", count: null });
    expect(first.counts).toEqual([3, undefined]);
    expect(second.counts).toEqual([null]);
    expect(first.refusals).toEqual([]);

    // Leaving one view unsubscribes it alone, and a frame in flight for it reaches nobody.
    stopFirst();
    expect(socket.unsubscribes()).toEqual([{ type: "unsubscribe", sub: one.sub }]);
    socket.receive({ type: "backlink_count", sub: one.sub, issue: "ACME-1" });
    expect(first.counts).toHaveLength(2);
    expect(socket.closedWith).toBeUndefined();
  } finally {
    stopSecond();
    stopFirst();
    stopFeed();
  }
});

// Dispatch starts a backlink_count view before it checks the reader's right to the issue, so its
// NOT_FOUND refusal follows a subscription that holds a slot of the socket's cap. The page tells
// Dispatch to let go of it, once, tells the view's handlers, keeps its socket and the event feed,
// and sends the view on no later socket.
test("a backlink_count view refused NOT_FOUND is unsubscribed once, reported and never sent again", () => {
  jest.useFakeTimers();
  const feed = eventFeed();
  const count = backlinkCountView();
  const stopFeed = live.subscribeEvents(feed.handlers);
  const stopCount = live.subscribeBacklinkCount("ACME-1", count.handlers);
  try {
    const socket = sockets.latest();
    socket.open();
    startFeed(socket, "10");
    const { sub } = backlinkSubscription(socket, "ACME-1");
    const refusal = { code: "NOT_FOUND", message: "no issue ACME-1" };
    socket.receive({ type: "error", sub, ...refusal });
    expect(socket.unsubscribes()).toEqual([{ type: "unsubscribe", sub }]);
    expect(count.refusals).toEqual([refusal]);
    expect(count.counts).toEqual([]);

    // The socket and the event feed stay: the page reads the issue as it did before the view.
    expect(socket.closedWith).toBeUndefined();
    const event = { id: 11, type: "issue.updated" } as unknown as LiveEventFrame["event"];
    const events = socket.subscribed("events").sub;
    socket.receive({ type: "event", sub: events, id: "11", event });
    expect(feed.events).toEqual([{ id: "11", event }]);

    // A reconnect sends the feed again and not the refused view, which the page no longer holds.
    restart(socket);
    const next = sockets.latest();
    next.open();
    expect(next.subscribes().map((frame) => frame.view.kind)).toEqual(["events"]);
    // Nor later: no retry of the refused view waits to be sent on the open socket.
    jest.advanceTimersByTime(10_000);
    expect(next.subscribes().map((frame) => frame.view.kind)).toEqual(["events"]);
    // Leaving the page says nothing more of it: the one unsubscribe went out on the first socket.
    stopCount();
    expect(socket.unsubscribes()).toEqual([{ type: "unsubscribe", sub }]);
    expect(next.unsubscribes()).toEqual([]);
    expect(count.refusals).toHaveLength(1);
  } finally {
    stopCount();
    stopFeed();
  }
});

// An older build that knows no backlink_count view refuses it with INVALID_FRAME during a roll,
// and the page does not give the view up: the socket stays open with nothing more sent on it, and
// the next socket the page opens for any other reason sends the view again with the event feed,
// and its first frame reaches the view's handlers.
test("a backlink_count view refused INVALID_FRAME is kept for the next socket, which sends it again", () => {
  jest.useFakeTimers();
  const feed = eventFeed();
  const count = backlinkCountView();
  const stopFeed = live.subscribeEvents(feed.handlers);
  const stopCount = live.subscribeBacklinkCount("ACME-1", count.handlers);
  try {
    const socket = sockets.latest();
    socket.open();
    startFeed(socket, "10");
    const { sub } = backlinkSubscription(socket, "ACME-1");
    const sent = socket.sent.length;
    socket.receive({
      type: "error",
      sub,
      code: "INVALID_FRAME",
      message: "unknown view kind backlink_count",
    });

    // No reconnect follows, and nothing more goes out on this socket, now or later.
    expect(socket.closedWith).toBeUndefined();
    jest.advanceTimersByTime(10_000);
    expect(sockets.sockets).toHaveLength(1);
    expect(socket.sent).toHaveLength(sent);
    const event = { id: 11, type: "issue.updated" } as unknown as LiveEventFrame["event"];
    const events = socket.subscribed("events").sub;
    socket.receive({ type: "event", sub: events, id: "11", event });
    expect(feed.events).toEqual([{ id: "11", event }]);

    // The socket is lost for an ordinary reason, and the next one sends the view again, under the
    // same sub, beside the event feed.
    restart(socket);
    const next = sockets.latest();
    next.open();
    expect(next.subscribes().map((frame) => frame.view.kind)).toEqual(["events", "backlink_count"]);
    expect(backlinkSubscription(next, "ACME-1")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "backlink_count", issue: "ACME-1" },
    });
    next.receive({ type: "backlink_count", sub, issue: "ACME-1", count: 4 });
    expect(count.counts).toEqual([4]);
    // The view is not given up, so its handlers are never told it was refused.
    expect(count.refusals).toEqual([]);
  } finally {
    stopCount();
    stopFeed();
  }
});

// A view the socket's process refused as unknown holds nothing there, so a page that leaves it
// says nothing to that socket, and no socket the page opens after sends the view.
test("leaving a backlink_count view refused INVALID_FRAME sends no unsubscribe", () => {
  jest.useFakeTimers();
  const count = backlinkCountView();
  const stopFeed = live.subscribeEvents(eventFeed().handlers);
  const stopCount = live.subscribeBacklinkCount("ACME-1", count.handlers);
  try {
    const socket = sockets.latest();
    socket.open();
    const { sub } = backlinkSubscription(socket, "ACME-1");
    socket.receive({
      type: "error",
      sub,
      code: "INVALID_FRAME",
      message: "unknown view kind backlink_count",
    });
    expect(count.refusals).toEqual([]);
    stopCount();
    expect(socket.unsubscribes()).toEqual([]);

    restart(socket);
    const next = sockets.latest();
    next.open();
    expect(next.subscribes().map((frame) => frame.view.kind)).toEqual(["events"]);
  } finally {
    stopCount();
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
    socket.receive({
      type: "events_start",
      sub: socket.subscribed("events").sub,
      since: "3",
      replay_complete: false,
    });
    expect(feed.starts).toEqual([]);
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(999);
    expect(sockets.sockets).toHaveLength(1);
    jest.advanceTimersByTime(1);
    expect(sockets.sockets).toHaveLength(2);
    sockets.latest().open();
    startFeed(sockets.latest());
    expect(feed.gaps).toEqual([true]);

    sockets.latest().drop(1006);
    jest.advanceTimersByTime(2_000);
    expect(sockets.sockets).toHaveLength(3);
    window.dispatchEvent(new Event("offline"));
    expect(sockets.latest().closedWith).toBe(4000);
    expect(live.state().state).toBe("reconnecting");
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
    sockets.latest().drop(1006);
    jest.advanceTimersByTime(1_000);
    sockets.latest().drop(1006);
    jest.advanceTimersByTime(2_000);
    sockets.latest().drop(1006);
    const attempts = sockets.sockets.length;
    expect(attempts).toBe(3);

    window.dispatchEvent(new Event("online"));
    expect(sockets.sockets).toHaveLength(attempts + 1);
    jest.advanceTimersByTime(5_000);
    expect(sockets.sockets).toHaveLength(attempts + 1);
    sockets.latest().drop(1006);
    jest.advanceTimersByTime(1_000);
    expect(sockets.sockets).toHaveLength(attempts + 2);

    const pending = sockets.latest();
    window.dispatchEvent(new Event("online"));
    expect(pending.closedWith).toBe(4000);
    expect(sockets.sockets).toHaveLength(attempts + 3);
    sockets.latest().open();
    expect(live.state()).toMatchObject({ state: "open", since: null, stuck: false });
    startFeed(sockets.latest());
    expect(feed.gaps).toEqual([true]);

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
      sockets.latest().drop(1006);
      if (moment === "handshake") {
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
    expect(feed.gaps).toEqual([false]);

    socket.receive(refusal(sub));
    jest.advanceTimersByTime(1_999);
    expect(socket.subscribes()).toHaveLength(2);
    jest.advanceTimersByTime(1);
    expect(socket.subscribes()).toHaveLength(3);

    socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
    expect(feed.gaps).toEqual([false, true]);
    socket.receive(refusal(sub));
    jest.advanceTimersByTime(1_000);
    expect(socket.subscribes()).toHaveLength(4);
    expect(sockets.sockets).toHaveLength(1);
    expect(socket.closedWith).toBeUndefined();
    expect(live.state().state).toBe("open");

    socket.receive(refusal(sub));
    restart(socket);
    sockets.latest().open();
    expect(sockets.latest().subscribes()).toHaveLength(1);
    jest.advanceTimersByTime(10_000);
    expect(sockets.latest().subscribes()).toHaveLength(1);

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
    expect(feed.gaps).toEqual([false]);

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

test("a feed dropped during its backoff is unsubscribed, so its slot goes back", () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const feed = eventFeed();
  const stop = live.subscribeEvents(feed.handlers);
  try {
    const socket = sockets.latest();
    socket.open();
    const { sub } = socket.subscribed("events");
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

bunTest.describe("live feed", () => {
  let client: QueryClient;

  beforeEach(() => {
    jest.useFakeTimers();
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  });

  afterEach(() => {
    client.clear();
  });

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
    const random = spyOn(Math, "random").mockReturnValue(0.5);
    try {
      withFeed(() => {
        const socket = sockets.latest();
        socket.open();
        const { sub } = socket.subscribed("events");
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
        socket.receive({ type: "ended", sub, reason: "behind" });
        socket.receive({ type: "ended", sub, reason: "behind" });
        expect(socket.readyState, "the socket stays open").toBe(1);
        expect(liveFeedUp(client), "the feed ended and not sent again").toBe(false);
        jest.advanceTimersByTime(1_000);
        expect(socket.subscribes(), "the feed sent again after the backoff").toHaveLength(3);
        expect(liveFeedUp(client), "the feed sent again, not started yet").toBe(false);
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

  test("the live feed reads down once Dispatch refuses a subscription it had started", () => {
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
    const random = spyOn(Math, "random").mockReturnValue(0.5);
    try {
      withFeed(() => {
        const socket = sockets.latest();
        socket.open();
        expect(liveFeedUp(client), "the feed sent on the open socket, not started yet").toBe(false);
        const { sub } = socket.subscribed("events");
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
        expect(liveFeedUp(client), "the feed started").toBe(true);
        socket.receive({ type: "ended", sub, reason: "behind" });
        expect(socket.subscribes(), "the feed sent again at once").toHaveLength(2);
        expect(liveFeedUp(client), "the feed sent again, not started yet").toBe(false);
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: true });
        expect(liveFeedUp(client), "the feed started again").toBe(true);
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
    expect(client.getQueryCache().hasListeners(), "a live socket made for the client").toBe(false);
    withFeed((stop) => {
      sockets.latest().open();
      stop();
      expect(liveFeedUp(client), "a socket that holds no event feed").toBe(false);
    });
  });

  test("a listener hears the live feed start again after each gap, with whether Dispatch replayed the gap whole", () => {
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
        socket.receive({ type: "ended", sub, reason: "behind" });
        socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
        expect(heard, "the start after Dispatch ended the feed").toEqual([false]);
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
});
