import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import {
  focusManager,
  QueryClient,
  QueryClientProvider,
  QueryObserver,
  useQuery,
} from "@tanstack/react-query";
import {
  act,
  type RenderResult,
  render,
  renderHook,
  waitFor,
  within,
} from "@testing-library/react";
import type { ReactNode } from "react";

import { api } from "../api/client";
import { useEventFeed, WHOLE_CACHE_REFRESH_MS } from "../api/event-feed";
import { liveSocketFor } from "../api/live-socket";
import { GITHUB, inboxQuery } from "../api/queries";
import * as queryClientModule from "../api/query-client";
import { DispatchQueryClient } from "../api/query-client";
import { MIN_REFETCH_INTERVAL_MS } from "../api/query-refresh";
import type { AuthenticatedUser, DispatchEvent, LiveServerFrame } from "../api/types";
import { credentialPendingQuery } from "../features/credentials/pending";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { DeploymentResilience } from "../features/shell/DeploymentResilience";
import { quietConsoleError } from "./act-warnings";
import { realClock, tick } from "./fake-clock";
import {
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
  RESTART_RECONNECT_MS,
} from "./live-socket-harness";

let sockets: FakeLiveSockets;
const clients: QueryClient[] = [];

beforeEach(() => {
  sockets = installFakeLiveSockets();
});

afterEach(() => {
  for (const client of clients.splice(0)) {
    liveSocketFor(client).close();
    client.clear();
  }
  sockets.restore();
});

/** A query client whose live socket this file's teardown closes: TanStack's, or the production
 *  `DispatchQueryClient` where a test reads the never-cancel refetch it adds. */
function newClient(
  queries: { staleTime?: number } = {},
  Client: typeof QueryClient = QueryClient
): QueryClient {
  const client = new Client({ defaultOptions: { queries: { retry: false, ...queries } } });
  clients.push(client);
  return client;
}

function wrapperFor(client: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }): ReactNode {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  };
}

const WHOLE_CACHE_PROBE = ["whole-cache-refresh-probe"] as const;

/**
 * Counts whole-cache refreshes: a refresh that names no target marks every query the app holds
 * stale, and no event names this probe's key, so each time the probe goes stale is one of them.
 * The probe is made fresh again at once, ready for the next. Returns the count and a restore.
 */
function countWholeCacheRefreshes(queryClient: QueryClient): {
  count: () => number;
  restore: () => void;
} {
  let refreshes = 0;
  queryClient.setQueryData(WHOLE_CACHE_PROBE, refreshes);
  const unsubscribe = queryClient.getQueryCache().subscribe((change) => {
    if (
      change.type === "updated" &&
      change.action.type === "invalidate" &&
      change.query.queryKey[0] === WHOLE_CACHE_PROBE[0]
    ) {
      refreshes += 1;
      queryClient.setQueryData(WHOLE_CACHE_PROBE, refreshes);
    }
  });
  return {
    count: () => refreshes,
    restore: () => {
      unsubscribe();
      queryClient.removeQueries({ exact: true, queryKey: WHOLE_CACHE_PROBE });
    },
  };
}

function issueUpdated(id: number, title = `title-${id}`): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-09-23T00:00:00Z",
    id,
    issue_key: "CORE-1",
    notify: true,
    payload: { key: "CORE-1", title },
    project: "CORE",
    seq: id,
    type: "issue.updated",
  } as DispatchEvent;
}

/** An event that refreshes nothing this page holds: another person's read state. */
function quietEvent(id: number): DispatchEvent {
  return {
    actor: { id: "bob", kind: "user" },
    created_at: "2026-09-23T00:00:00Z",
    id,
    issue_key: null,
    notify: false,
    payload: { login: "bob" },
    seq: id,
    type: "user_state.updated",
  } as unknown as DispatchEvent;
}

/** Dispatch's frame for `event` on the feed's subscription `sub`. */
function eventFrame(sub: string, event: { readonly id: number }): LiveServerFrame {
  return { type: "event", sub, id: String(event.id), event: event as DispatchEvent };
}

function receive(socket: FakeLiveSocket, ...frames: LiveServerFrame[]): void {
  act(() => {
    for (const frame of frames) socket.receive(frame);
  });
}

/** Opens the socket the feed subscribed on, and Dispatch starts the feed after `since`, saying its
 *  replay covers the gap only with `replayComplete`. Without it, a start after a gap is one whose
 *  replay may have missed events - a resume above a reset log's head, or none at all. */
function openFeed(since = "0", replayComplete = false): { socket: FakeLiveSocket; sub: string } {
  const socket = sockets.latest();
  act(() => socket.open());
  const { sub } = socket.subscribed("events");
  receive(socket, { type: "events_start", sub, since, replay_complete: replayComplete });
  return { socket, sub };
}

/** Dispatch rotates the socket (4001) and the page's next one opens: the feed's next send. */
function rotate(): FakeLiveSocket {
  act(() => sockets.latest().drop(4001));
  const next = sockets.latest();
  act(() => next.open());
  return next;
}

/** The sign-in check's answer as AuthGate holds it when the app mounts. Every answer carries an
 *  event head; `"0"` is an empty log, which the feed resumes from as it does any other. */
function signIn(queryClient: QueryClient, eventHead = "0"): void {
  const user: AuthenticatedUser = { event_head: eventHead, kind: "user", login: "alice" };
  queryClient.setQueryData(["whoami"], user);
}

test("a drop resumes from the cursor and a missed gap refreshes Dispatch, not GitHub", async () => {
  jest.useFakeTimers();
  // No jitter below the base: the first retry waits 750 ms.
  const random = spyOn(Math, "random").mockReturnValue(0);
  const queryClient = newClient();
  const wholeCache = countWholeCacheRefreshes(queryClient);
  const fetches = { checks: 0, issues: 0 };

  // An infinite `staleTime` keeps TanStack's own refetch-on-reconnect out of the result: these
  // queries are never stale by time, so any refetch below is the feed's doing. GitHub's answer
  // is independent of Dispatch's log and must stay out of the catch-all refresh.
  function Probe(): ReactNode {
    useEventFeed();
    useQuery({
      meta: GITHUB.meta,
      queryFn: async () => ++fetches.checks,
      queryKey: ["github-link-checks", "https://github.com/acme/widgets/pull/1", "c0ffee"],
      staleTime: Number.POSITIVE_INFINITY,
    });
    useQuery({
      queryFn: async () => ++fetches.issues,
      queryKey: ["issues", "project", "CORE"],
      staleTime: Number.POSITIVE_INFINITY,
    });
    return null;
  }

  const view = render(
    <QueryClientProvider client={queryClient}>
      <Probe />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(fetches).toEqual({ checks: 1, issues: 1 }));
    const { socket, sub } = openFeed("6");
    // The page's first subscription names no cursor, and refreshes nothing: its reads are its own.
    expect(socket.subscribed("events")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "events" },
    });
    receive(socket, eventFrame(sub, quietEvent(7)));
    await advance(150);
    expect(fetches).toEqual({ checks: 1, issues: 1 });
    expect(wholeCache.count()).toBe(0);

    act(() => socket.drop(1006));
    await waitFor(() => expect(sockets.sockets).toHaveLength(2));
    const again = sockets.latest();
    act(() => again.open());
    expect(again.subscribed("events")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "events" },
      resume: { since: "7" },
    });
    // While no socket carried the feed, Dispatch's log was reset: the resume is above its head, so
    // Dispatch starts at the head and replays nothing the page missed. Once the feed starts again
    // Dispatch queries refresh within a second of their last fetch; GitHub's answer stays fresh.
    receive(again, { type: "events_start", sub, since: "3", replay_complete: false });
    await waitFor(() => expect(fetches).toEqual({ checks: 1, issues: 2 }));
    expect(wholeCache.count()).toBe(1);
  } finally {
    view.unmount();
    random.mockRestore();
    wholeCache.restore();
    realClock();
  }
});

test.each([
  { replayComplete: true, reads: 0 },
  { replayComplete: false, reads: 1 },
])(
  "a rotation with replay_complete=$replayComplete reads the Inbox $reads times",
  async ({ replayComplete, reads }) => {
    jest.useFakeTimers();
    const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
    const wholeCache = countWholeCacheRefreshes(queryClient);
    const options = inboxQuery();
    queryClient.setQueryData(options.queryKey, []);
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
    const unsubscribe = new QueryObserver(queryClient, options).subscribe(() => {});
    const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
    try {
      const { socket, sub } = openFeed("5");
      receive(socket, eventFrame(sub, quietEvent(6)), eventFrame(sub, quietEvent(7)));
      await advance(300);
      expect(getInbox).not.toHaveBeenCalled();
      expect(wholeCache.count()).toBe(0);

      const again = rotate();
      expect(sockets.sockets).toHaveLength(2);
      expect(again.subscribed("events")).toEqual({
        type: "subscribe",
        sub,
        view: { kind: "events" },
        resume: { since: "7" },
      });
      receive(again, {
        type: "events_start",
        sub,
        since: replayComplete ? "7" : "8",
        replay_complete: replayComplete,
      });
      await advance(300);
      expect(getInbox).toHaveBeenCalledTimes(reads);
      expect(wholeCache.count()).toBe(reads);
    } finally {
      hook.unmount();
      unsubscribe();
      getInbox.mockRestore();
      wholeCache.restore();
      realClock();
    }
  }
);

test("a page that has applied no event resumes from events_start after a rotation", () => {
  const queryClient = newClient();
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
  try {
    const socket = sockets.latest();
    act(() => socket.open());
    const { sub } = socket.subscribed("events");
    expect(socket.subscribed("events")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "events" },
    });
    receive(socket, { type: "events_start", sub, since: "120", replay_complete: false });

    expect(rotate().subscribed("events")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "events" },
      resume: { since: "120" },
    });
  } finally {
    hook.unmount();
  }
});

test("an out-of-order lower id never lowers the cursor", () => {
  const queryClient = newClient();
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
  try {
    const { socket, sub } = openFeed("99");
    // A higher id arrives first, then a lower one out of order - a transaction that committed
    // after a later one, which Dispatch forwards rather than filters by id.
    receive(socket, eventFrame(sub, quietEvent(101)), eventFrame(sub, quietEvent(100)));
    const again = rotate();
    expect(again.subscribed("events").resume).toEqual({ since: "101" });

    // A held cursor does not follow events_start either: a start Dispatch clamped to a lower
    // head leaves it where it was.
    receive(again, { type: "events_start", sub, since: "100", replay_complete: false });
    expect(rotate().subscribed("events").resume).toEqual({ since: "101" });
  } finally {
    hook.unmount();
  }
});

/** Moves the fake clock `ms` on, in steps fine enough for the windows this file pins. */
const advance = (ms: number) => tick(ms, 50);

// An unknown write must never invalidate a query outside the identifiers its JSON names. Which
// identifiers name which reads is `unknownEventTargets`'s, tested in api/event-compatibility.test.ts;
// these rows test the feed's two branches that hand an event to it.
const compatibilityKeys = [
  ["issue", "CORE-1"],
  ["issue-summary", "CORE-1"],
  ["asks", "CORE-1"],
  ["comments", "CORE-1"],
  ["issue", "CORE-2"],
  ["issue-summary", "CORE-2"],
  ["asks", "CORE-2"],
  ["comments", "CORE-2"],
  ["project", "OTHER", "artifacts"],
  ["github-link-checks", "unrelated"],
] as const;
const CORE_1_READS = [
  ["issue", "CORE-1"],
  ["issue-summary", "CORE-1"],
  ["asks", "CORE-1"],
  ["comments", "CORE-1"],
];

/**
 * Renders the feed and the shell's notice over `compatibilityKeys`, delivers `event` as event 8
 * after event 7, and answers which keys it refreshed, whether Reload shows and whether the event
 * log is as it was. Every delivery must leave the whole cache alone and the cursor at event 8.
 */
async function deliverToFeed(
  event: object,
  { completeReplay = false } = {}
): Promise<{ refreshed: readonly (readonly string[])[]; reload: boolean; logKept: boolean }> {
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  for (const key of compatibilityKeys) queryClient.setQueryData(key, { loaded: true });
  const log = { pages: [[issueUpdated(7)]], pageParams: [undefined] };
  queryClient.setQueryData(["events", "CORE-1"], log);
  const wholeCache = countWholeCacheRefreshes(queryClient);
  const logged = quietConsoleError();
  const view = render(
    <QueryClientProvider client={queryClient}>
      <CompatibilityProbe />
    </QueryClientProvider>
  );
  try {
    let { socket, sub } = openFeed();
    if (completeReplay) {
      act(() => socket.restart());
      await advance(RESTART_RECONNECT_MS);
      ({ socket, sub } = openFeed("7", true));
    }
    const delivered = { ...event, id: 8, seq: 8 };
    receive(socket, eventFrame(sub, delivered));
    await advance(200);
    expect(wholeCache.count()).toBe(0);
    expect(rotate().subscribed("events").resume).toEqual({ since: "8" });
    return {
      logKept: Bun.deepEquals(queryClient.getQueryData(["events", "CORE-1"]), log),
      refreshed: compatibilityKeys.filter(
        (key) => queryClient.getQueryState(key)?.isInvalidated === true
      ),
      reload: within(view.container).queryByRole("button", { name: "Reload" }) !== null,
    };
  } finally {
    view.unmount();
    logged.mockRestore();
    wholeCache.restore();
    realClock();
  }
}

for (const [branch, event] of [
  ["an unknown type", { type: "future.event", issue_key: "CORE-1", project: "CORE", payload: {} }],
  [
    "a known type whose payload this build cannot read",
    { type: "project.created", issue_key: "CORE-1", payload: {} },
  ],
] as const) {
  test(`${branch} refreshes only the reads its ids name and immediately offers Reload`, async () => {
    expect(await deliverToFeed(event)).toEqual({
      logKept: true,
      refreshed: CORE_1_READS,
      reload: true,
    });
  });
}

test("an unknown type a complete replay delivers refreshes only the reads its ids name", async () => {
  const event = { type: "future.event", issue_key: "CORE-1", project: "CORE", payload: {} };
  expect(await deliverToFeed(event, { completeReplay: true })).toEqual({
    logKept: true,
    refreshed: CORE_1_READS,
    reload: true,
  });
});

// A fault in this page's own cache writes is no sign of a newer server: the event was read, so its
// own reads refresh, and no Reload is offered for it.
test("a known event whose cache write fails refreshes its reads and offers no Reload", async () => {
  const hear = spyOn(queryClientModule, "hearLiveEvent").mockImplementation(() => {
    throw new Error("a fault of this page");
  });
  try {
    const { refreshed, reload } = await deliverToFeed(issueUpdated(8));
    expect(hear).toHaveBeenCalledTimes(1);
    expect({ reload, summary: refreshed.some((key) => key[0] === "issue-summary") }).toEqual({
      reload: false,
      summary: true,
    });
  } finally {
    hear.mockRestore();
  }
});

function CompatibilityProbe(): ReactNode {
  useEventFeed();
  return <DeploymentResilience />;
}

test("document.retired refreshes its issue's reads and does not refresh everything", async () => {
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  const watched = [
    ["artifacts", "CORE-1"],
    ["artifact", "artifact-3"],
    ["decisions", "CORE-1"],
    ["issue", "CORE-2"],
    ["user-state"],
  ] as const;
  for (const key of watched) {
    queryClient.setQueryData(key, { loaded: true });
  }
  const isStale = (key: readonly unknown[]) =>
    queryClient.getQueryCache().find({ queryKey: key, exact: true })?.isStale();
  const wholeCache = countWholeCacheRefreshes(queryClient);
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
  try {
    const { socket, sub } = openFeed();
    const retired = {
      ...quietEvent(10),
      issue_key: "CORE-1",
      project: "CORE",
      type: "document.retired",
      payload: {
        artifact_id: "artifact-3",
        ref_key: "CORE-1/decisions-md",
        name: "decisions.md",
        role: "decisions",
        reason: "Converted to decision blocks.",
        superseded_approval: null,
        versions_through: 2,
      },
    };
    receive(socket, eventFrame(sub, retired));
    await advance(200);
    expect(wholeCache.count()).toBe(0);
    expect(isStale(["artifacts", "CORE-1"])).toBe(true);
    expect(isStale(["artifact", "artifact-3"])).toBe(true);
    expect(isStale(["decisions", "CORE-1"])).toBe(true);
    expect(isStale(["issue", "CORE-2"])).toBe(false);
    expect(isStale(["user-state"])).toBe(false);
  } finally {
    hook.unmount();
    wholeCache.restore();
    realClock();
  }
});

test("repeated gaps cost one refresh plus a trailing one", async () => {
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  const wholeCache = countWholeCacheRefreshes(queryClient);
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
  try {
    openFeed();
    // Dispatch restarting node by node closes the socket again and again (1012), and every
    // socket after it reports a gap whose replay Dispatch does not say is complete (`openFeed`);
    // each gap asks the scheduler for a whole-cache refresh.
    for (let index = 0; index < 6; index += 1) {
      act(() => sockets.latest().restart());
      await advance(RESTART_RECONNECT_MS);
      openFeed();
      await advance(100 - RESTART_RECONNECT_MS);
    }
    expect(sockets.sockets).toHaveLength(7);
    await advance(500);
    expect(wholeCache.count()).toBe(1);

    // One trailing refresh carries whatever the later gaps asked for, once the window is out.
    await advance(WHOLE_CACHE_REFRESH_MS);
    expect(wholeCache.count()).toBe(2);
    await advance(500);
    expect(wholeCache.count()).toBe(2);
  } finally {
    hook.unmount();
    wholeCache.restore();
    realClock();
  }
});

test("the credential list held null is asked again after a gap", async () => {
  jest.useFakeTimers();
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const queryClient = newClient();
  let hook: { unmount: () => void } | undefined;
  try {
    // A Dispatch with no secrets broker answered the list with `null`, which no refresh asks again.
    await queryClient.prefetchQuery(credentialPendingQuery());
    expect(queryClient.getQueryData(credentialPendingQuery().queryKey)).toBeNull();
    hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
    openFeed();

    // A rotation is no gap, and asks nothing.
    rotate();
    await advance(150);
    expect(getCredentialPending).toHaveBeenCalledTimes(1);

    // A gap is the one moment the server may have restarted, perhaps with a broker configured. A
    // replay that covers the gap says nothing of that, so the list is asked again even then.
    const before = sockets.sockets.length;
    act(() => sockets.latest().restart());
    await waitFor(() => expect(sockets.sockets).toHaveLength(before + 1));
    openFeed("0", true);
    await waitFor(() => expect(getCredentialPending).toHaveBeenCalledTimes(2));
  } finally {
    hook?.unmount();
    getCredentialPending.mockRestore();
    realClock();
  }
});

// While Dispatch cannot start the feed - its database does not answer - it ends each subscription
// a second after it is sent. A refresh at each send would refetch every query of every tab for as
// long as the outage lasts; the page refreshes once, when the feed starts again with a replay that
// does not cover the gap (one that does refreshes nothing, as any complete resume does).
test("ended frames with no events_start back off and cost one refresh once the feed starts", async () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  const wholeCache = countWholeCacheRefreshes(queryClient);
  // A window shorter than every backoff, so a refresh at each send would show as one each.
  const hook = renderHook(() => useEventFeed({ wholeCacheRefreshMs: 100 }), {
    wrapper: wrapperFor(queryClient),
  });
  const ended = (sub: string) => ({ type: "ended", sub, reason: "behind" }) as const;
  try {
    const { socket, sub } = openFeed("30");
    receive(socket, ended(sub));
    expect(socket.subscribes()).toHaveLength(2);
    for (const [index, wait] of [1_000, 2_000, 4_000].entries()) {
      receive(socket, ended(sub));
      act(() => jest.advanceTimersByTime(wait - 1));
      expect(socket.subscribes()).toHaveLength(2 + index);
      act(() => jest.advanceTimersByTime(1));
      expect(socket.subscribes()).toHaveLength(3 + index);
    }
    act(() => jest.advanceTimersByTime(1_000));
    expect(wholeCache.count()).toBe(0);

    receive(socket, { type: "events_start", sub, since: "30", replay_complete: false });
    await advance(1_000);
    expect(wholeCache.count()).toBe(1);
  } finally {
    realClock();
    hook.unmount();
    random.mockRestore();
    wholeCache.restore();
  }
});

// The page's queries are read when it loads, and a first handshake that failed leaves the feed
// covering none of what followed; `online` resets the backoff and reopens at once.
const firstOpenAfterFailure = [
  ["the backoff timer", () => {}],
  ["an online event", () => window.dispatchEvent(new Event("online"))],
] as const;

test.each(firstOpenAfterFailure)(
  "the open after a first handshake that failed refreshes everything (%s)",
  async (_reopen, reopen) => {
    const random = spyOn(Math, "random").mockReturnValue(0);
    const queryClient = newClient();
    const wholeCache = countWholeCacheRefreshes(queryClient);
    const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
    try {
      // What a network change does to a handshake: it fails before the socket opens.
      act(() => sockets.latest().fail());
      act(() => reopen());
      await waitFor(() => expect(sockets.sockets).toHaveLength(2));
      openFeed();
      await waitFor(() => expect(wholeCache.count()).toBe(1));
    } finally {
      hook.unmount();
      random.mockRestore();
      wholeCache.restore();
    }
  }
);

test("the first subscription resumes from the sign-in check's event head", async () => {
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  signIn(queryClient, "41");
  queryClient.setQueryData(["issue", "CORE-1"], { key: "CORE-1" });
  // A key no event below names: only a whole-cache refresh would reach it.
  const unnamed = ["unrelated-query"];
  queryClient.setQueryData(unnamed, { loaded: true });
  const wholeCache = countWholeCacheRefreshes(queryClient);
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
  try {
    const socket = sockets.latest();
    act(() => socket.open());
    const { sub } = socket.subscribed("events");
    expect(socket.subscribed("events")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "events" },
      resume: { since: "41" },
    });

    // Dispatch replays what committed since the sign-in check answered, which no read of the page
    // holds; each replayed event refreshes its own keys, and nothing else is read again.
    receive(
      socket,
      { type: "events_start", sub, since: "41", replay_complete: true },
      eventFrame(sub, issueUpdated(42)),
      eventFrame(sub, issueUpdated(43))
    );
    await waitFor(() =>
      expect(queryClient.getQueryState(["issue", "CORE-1"])?.isInvalidated).toBe(true)
    );
    await advance(150);
    expect(queryClient.getQueryState(unnamed)?.isInvalidated).toBe(false);
    expect(wholeCache.count()).toBe(0);
    expect(rotate().subscribed("events").resume).toEqual({ since: "43" });
  } finally {
    hook.unmount();
    wholeCache.restore();
    realClock();
  }
});

test("a later sign-in check does not move the start point", () => {
  const queryClient = newClient();
  signIn(queryClient, "41");
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
  try {
    // The check is read again (a 1008 asks it) with a newer head before the first socket opens;
    // the page's reads were made after the first answer, so the feed starts there.
    act(() => signIn(queryClient, "90"));
    const socket = sockets.latest();
    act(() => socket.open());
    expect(socket.subscribed("events").resume).toEqual({ since: "41" });
  } finally {
    hook.unmount();
  }
});

// W14. Every answer carries a head, so there is no page that subscribes without one: an empty
// log answers "0", which the feed resumes from, and Dispatch replays the whole log to it.
test("an empty log's head is resumed from like any other", () => {
  const queryClient = newClient();
  signIn(queryClient);
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
  try {
    const socket = sockets.latest();
    act(() => socket.open());
    const { sub } = socket.subscribed("events");
    expect(socket.subscribed("events")).toEqual({
      type: "subscribe",
      sub,
      view: { kind: "events" },
      resume: { since: "0" },
    });
    // A start Dispatch clamped to its own head leaves the cursor where the page put it.
    receive(socket, { type: "events_start", sub, since: "0", replay_complete: true });
    expect(rotate().subscribed("events").resume).toEqual({ since: "0" });
  } finally {
    hook.unmount();
  }
});

interface DeferredListQuery {
  key: readonly unknown[];
  queryFn: () => Promise<string>;
  release: (load: number) => void;
  releaseAll: () => void;
  starts: () => number;
}

/**
 * A list query whose every load is released by the test, so a scenario can say exactly which
 * load is in flight when an event arrives. `starts` counts loads; `release(n)` answers load n.
 */
function deferredListQuery(): DeferredListQuery {
  const pending = new Map<number, (body: string) => void>();
  let starts = 0;
  return {
    key: ["issues", "project", "CORE"],
    queryFn: () => {
      const load = ++starts;
      return new Promise<string>((resolve) => pending.set(load, resolve));
    },
    release: (load: number) => pending.get(load)?.(`list-${load}`),
    // No load may outlive its test: a promise still pending at teardown keeps the runner's
    // event loop holding a query function from a torn-down render.
    releaseAll: () => {
      for (const [load, resolve] of pending) {
        resolve(`list-${load}`);
      }
      pending.clear();
    },
    starts: () => starts,
  };
}

/** The list surface the deferred-load scenarios render: the feed plus one list query. */
function ListProbe({ list }: { list: DeferredListQuery }): ReactNode {
  useEventFeed();
  const { data } = useQuery({ queryFn: list.queryFn, queryKey: list.key });
  return <p>{data ?? "loading"}</p>;
}

test("an event during a list's first load keeps that load and fetches the list once more after it lands", async () => {
  // On the fake clock from the first render, so each window this test holds still across - the
  // load in flight, and the interval no second refresh may start inside - is moved past rather
  // than waited out.
  jest.useFakeTimers();
  // The production client's staleTime: a body that lands marked fresh would stay on screen for
  // half a minute, which is what makes skipping the second load a stale screen.
  const queryClient = newClient({ staleTime: 30_000 }, DispatchQueryClient);
  const list = deferredListQuery();
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ListProbe list={list} />
    </QueryClientProvider>
  );
  try {
    const page = within(view.container);
    await waitFor(() => expect(list.starts()).toBe(1));
    const { socket, sub } = openFeed();

    // The issue is renamed while the list's first request is still out. That request is the one
    // the page is waiting for: nothing cancels it, and no second request goes out beside it.
    receive(socket, eventFrame(sub, issueUpdated(1, "NEWTITLE")));
    await advance(300);
    expect(list.starts()).toBe(1);

    list.release(1);
    await waitFor(() => expect(page.getByText("list-1")).toBeTruthy());
    // Its body may predate the rename, so exactly one more load follows, and the page ends on it.
    await waitFor(() => expect(list.starts()).toBe(2));
    list.release(2);
    await waitFor(() => expect(page.getByText("list-2")).toBeTruthy());
    await advance(1_200);
    expect(list.starts()).toBe(2);
  } finally {
    realClock();
    view.unmount();
    list.releaseAll();
  }
});

test("a child's status move refreshes its parent's detail and no other issue's", async () => {
  jest.useFakeTimers();
  const queryClient = newClient();
  const fetches: Record<string, number> = { "CORE-1": 0, "CORE-2": 0, "CORE-3": 0 };
  const unsubscribes = Object.keys(fetches).map((key) =>
    new QueryObserver(queryClient, {
      queryFn: async () => {
        fetches[key] += 1;
        return { key };
      },
      queryKey: ["issue", key],
    }).subscribe(() => {})
  );
  let hook: { unmount: () => void } | undefined;

  try {
    await waitFor(() => expect(fetches).toEqual({ "CORE-1": 1, "CORE-2": 1, "CORE-3": 1 }));
    hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
    const { socket, sub } = openFeed();
    // CORE-2 is CORE-1's child; its own `issue.updated` names the ancestors further up.
    receive(
      socket,
      eventFrame(sub, {
        actor: { id: "s", kind: "session" },
        created_at: "2026-01-01T00:00:00Z",
        id: 1,
        issue_key: "CORE-1",
        notify: false,
        payload: { child_key: "CORE-2", from: "todo", to: "in_progress" },
        project: "CORE",
        seq: 4,
        type: "child.status",
      } as unknown as DispatchEvent)
    );

    await waitFor(() => expect(fetches["CORE-1"]).toBe(2));
    await advance(1_200);
    expect(fetches).toEqual({ "CORE-1": 2, "CORE-2": 1, "CORE-3": 1 });
  } finally {
    realClock();
    hook?.unmount();
    for (const unsubscribe of unsubscribes) {
      unsubscribe();
    }
  }
});

test("a steady event trickle on a slow first load gives that load and one more after it settles", async () => {
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: 30_000 }, DispatchQueryClient);
  const list = deferredListQuery();
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ListProbe list={list} />
    </QueryClientProvider>
  );

  try {
    const page = within(view.container);
    await waitFor(() => expect(list.starts()).toBe(1));
    const { socket, sub } = openFeed();

    // Events keep arriving, past the one-second mark, while the first load is still out: none of
    // them restarts it or sends a second request beside it.
    for (let index = 1; index <= 8; index += 1) {
      receive(socket, eventFrame(sub, issueUpdated(index)));
      await advance(150);
    }
    expect(list.starts()).toBe(1);

    // The held load lands and the reader leaves the skeleton.
    list.release(1);
    await waitFor(() => expect(page.getByText("list-1")).toBeTruthy());
    // It predates the later events, so exactly one more load starts, and the reader ends on it.
    await waitFor(() => expect(list.starts()).toBe(2));
    list.release(2);
    await waitFor(() => expect(page.getByText("list-2")).toBeTruthy());
    await advance(1_200);
    expect(list.starts()).toBe(2);
  } finally {
    realClock();
    view.unmount();
    list.releaseAll();
  }
});

test("a refresh owed to a list removed mid-load is not paid by its replacement, whose own events still refresh it", async () => {
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: 30_000 });
  const list = deferredListQuery();
  const renderProbe = () =>
    render(
      <QueryClientProvider client={queryClient}>
        <ListProbe list={list} />
      </QueryClientProvider>
    );
  let view: RenderResult = renderProbe();

  try {
    await waitFor(() => expect(list.starts()).toBe(1));
    const { socket, sub } = openFeed();

    // Load 1 owes a refresh once it settles; then the whole cache is dropped while it is still in
    // flight, which is what signing out does.
    receive(socket, eventFrame(sub, issueUpdated(1)));
    await advance(150);
    view.unmount();
    queryClient.removeQueries({ queryKey: ["issues"] });
    list.release(1);
    await advance(150);

    // Signing back in: the recreated list's first load owes nothing for the event before it. The
    // feed left with the first render and subscribes again with the second, on a socket of its
    // own.
    const signedInAgain = renderProbe();
    view = signedInAgain;
    await waitFor(() => expect(list.starts()).toBe(2));
    await act(async () => {
      await Promise.resolve();
    });
    const again = openFeed();
    list.release(2);
    await waitFor(() => expect(within(signedInAgain.container).getByText("list-2")).toBeTruthy());
    await advance(1_200);
    expect(list.starts()).toBe(2);

    // Its own next event refreshes it.
    receive(again.socket, eventFrame(again.sub, issueUpdated(2)));
    await waitFor(() => expect(list.starts()).toBe(3));
  } finally {
    realClock();
    view.unmount();
    list.releaseAll();
  }
});

// A resume Dispatch replays in full (`replay_complete`: the resume is at or below its head) missed
// nothing, so the start refreshes nothing; each replayed event refreshes what it changed. A start
// whose replay does not cover the gap refreshes everything, as before.
test("a resume whose replay Dispatch says is complete refreshes nothing, and one that is not refreshes everything", async () => {
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  const wholeCache = countWholeCacheRefreshes(queryClient);
  const hook = renderHook(() => useEventFeed({ wholeCacheRefreshMs: 100 }), {
    wrapper: wrapperFor(queryClient),
  });
  try {
    const { socket, sub } = openFeed("4");
    receive(socket, eventFrame(sub, issueUpdated(5)));
    await advance(150);

    // The socket is lost, and the page resumes after the event it applied: Dispatch's log still
    // holds it, so every event after it is replayed.
    act(() => socket.restart());
    await waitFor(() => expect(sockets.latest()).not.toBe(socket));
    const again = sockets.latest();
    act(() => again.open());
    expect(again.subscribed("events").resume).toEqual({ since: "5" });
    receive(again, { type: "events_start", sub, since: "5", replay_complete: true });
    await advance(400);
    expect(wholeCache.count()).toBe(0);

    // Lost again, and the log was reset under the cursor: Dispatch starts at its new head and
    // says the replay does not cover the gap.
    act(() => again.restart());
    await waitFor(() => expect(sockets.latest()).not.toBe(again));
    const third = sockets.latest();
    act(() => third.open());
    receive(third, { type: "events_start", sub, since: "2", replay_complete: false });
    await waitFor(() => expect(wholeCache.count()).toBe(1));
  } finally {
    hook.unmount();
    wholeCache.restore();
    realClock();
  }
});

test("a backwards system-clock step does not park the whole-cache throttle", async () => {
  const originalNow = Date.now;
  // On the fake clock, which this test's waits move on: the injected window below is crossed
  // rather than waited out. The real `Date.now` is taken first, since the step this test makes
  // replaces whichever one is installed.
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  const wholeCache = countWholeCacheRefreshes(queryClient);
  const hook = renderHook(() => useEventFeed({ wholeCacheRefreshMs: 1_000 }), {
    wrapper: wrapperFor(queryClient),
  });

  try {
    openFeed();
    act(() => sockets.latest().restart());
    await advance(RESTART_RECONNECT_MS);
    openFeed();
    await waitFor(() => expect(wholeCache.count()).toBe(1));

    // An NTP correction, a daylight-saving change, or someone setting the clock: the wall clock
    // steps an hour backwards. Read on a wall clock the last refresh is then an hour in the
    // future and the next one is scheduled an hour out; on a monotonic clock the window is
    // unaffected and this second incomplete replay still refreshes.
    const stepped = originalNow() - 60 * 60 * 1_000;
    Date.now = () => stepped;

    act(() => sockets.latest().restart());
    await advance(RESTART_RECONNECT_MS);
    openFeed();
    await waitFor(() => expect(wholeCache.count()).toBe(2));
  } finally {
    Date.now = originalNow;
    realClock();
    hook.unmount();
    wholeCache.restore();
  }
});

function agedInbox() {
  const queryClient = newClient({ staleTime: 30_000 });
  const options = inboxQuery();
  queryClient.mount();
  queryClient.setQueryData(options.queryKey, []);
  const observer = new QueryObserver(queryClient, options);
  const unsubscribe = observer.subscribe(() => {});
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
  queryClient
    .getQueryCache()
    .find({ exact: true, queryKey: options.queryKey })
    ?.setState({ dataUpdatedAt: Date.now() - 31_000 });
  const changeFocus = (focused: boolean) => act(() => focusManager.setFocused(focused));
  return {
    changeFocus,
    observer,
    stop: () => {
      hook.unmount();
      unsubscribe();
      queryClient.unmount();
      focusManager.setFocused(undefined);
      realClock();
    },
  };
}

test("returning to an aged Inbox reads rows whose project access changed while hidden", async () => {
  jest.useFakeTimers();
  const row = issueAsk({ id: "newly-visible" });
  const read = spyOn(api, "getInbox").mockResolvedValue([row]);
  const { changeFocus, observer, stop } = agedInbox();
  try {
    const { socket, sub } = openFeed();
    changeFocus(false);
    const access = { ...quietEvent(10), payload: {}, type: "project.access_changed" };
    receive(socket, eventFrame(sub, access));
    await advance(500);
    expect(read).not.toHaveBeenCalled();
    changeFocus(true);
    await advance(500);
    expect(read).toHaveBeenCalledTimes(1);
    expect(observer.getCurrentResult().data).toEqual([row]);
  } finally {
    stop();
    read.mockRestore();
  }
});

test.each(["event already queued", "event arrives after return", "incomplete replay"])(
  "a return to the aged Inbox coalesces with %s",
  async (scenario) => {
    jest.useFakeTimers();
    const read = spyOn(api, "getInbox").mockResolvedValue([]);
    const { changeFocus, stop } = agedInbox();
    try {
      const { socket, sub } = openFeed("5");
      const opened = {
        ...issueUpdated(6),
        payload: { id: "new-ask", kind: "question" },
        type: "ask.opened",
      };
      const frame = eventFrame(sub, opened);
      changeFocus(false);
      if (scenario === "incomplete replay") {
        const rotated = rotate();
        receive(rotated, { type: "events_start", sub, since: "6", replay_complete: false });
      } else if (scenario === "event already queued") {
        receive(socket, frame);
      }
      await advance(500);
      expect(read).not.toHaveBeenCalled();
      changeFocus(true);
      if (scenario === "event arrives after return") {
        await advance(25);
        receive(socket, frame);
      }
      await advance(500);
      expect(read).toHaveBeenCalledTimes(1);
      await advance(MIN_REFETCH_INTERVAL_MS * 2);
      expect(read).toHaveBeenCalledTimes(1);
    } finally {
      stop();
      read.mockRestore();
    }
  }
);

test("an event during the Inbox GET gets one trailing read after the quiet window", async () => {
  jest.useFakeTimers();
  const row = issueAsk({ id: "opened-during-read" });
  const first = Promise.withResolvers<(typeof row)[]>();
  const read = spyOn(api, "getInbox")
    .mockImplementationOnce(() => first.promise)
    .mockResolvedValue([row]);
  const { changeFocus, observer, stop } = agedInbox();
  try {
    const { socket, sub } = openFeed("5");
    changeFocus(false);
    changeFocus(true);
    await advance(500);
    expect(read).toHaveBeenCalledTimes(1);
    const opened = { ...issueUpdated(6), payload: { id: row.id }, type: "ask.opened" };
    receive(socket, eventFrame(sub, opened), eventFrame(sub, { ...opened, id: 7 }));
    await advance(MIN_REFETCH_INTERVAL_MS * 2);
    expect(read).toHaveBeenCalledTimes(1);
    await act(async () => first.resolve([]));
    await advance(MIN_REFETCH_INTERVAL_MS - 50);
    expect(read).toHaveBeenCalledTimes(1);
    expect(observer.getCurrentResult().data).toEqual([]);
    await advance(100);
    expect(read).toHaveBeenCalledTimes(2);
    expect(observer.getCurrentResult().data).toEqual([row]);
    await advance(MIN_REFETCH_INTERVAL_MS * 2);
    expect(read).toHaveBeenCalledTimes(2);
  } finally {
    first.resolve([]);
    stop();
    read.mockRestore();
  }
});
