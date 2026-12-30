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
import {
  GITHUB,
  inboxQuery,
  issueAsksQuery,
  issueDocumentAsksQuery,
  projectsQuery,
} from "../api/queries";
import * as queryClientModule from "../api/query-client";
import { DispatchQueryClient } from "../api/query-client";
import { MIN_REFETCH_INTERVAL_MS } from "../api/query-refresh";
import type { AuthenticatedUser, DispatchEvent, LiveServerFrame, Project } from "../api/types";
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

const privateArchive: Project = {
  created_at: issueUpdated(1).created_at,
  gated_steps: [],
  key: "CORE",
  name: "Private archive",
  open_asks: 0,
  proven_sessions: false,
};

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

function eventFrame(sub: string, event: { readonly id: number }): LiveServerFrame {
  return { type: "event", sub, id: String(event.id), event: event as DispatchEvent };
}

function receive(socket: FakeLiveSocket, ...frames: LiveServerFrame[]): void {
  act(() => {
    for (const frame of frames) socket.receive(frame);
  });
}

function openFeed(since = "0", replayComplete = false): { socket: FakeLiveSocket; sub: string } {
  const socket = sockets.latest();
  act(() => socket.open());
  const { sub } = socket.subscribed("events");
  receive(socket, { type: "events_start", sub, since, replay_complete: replayComplete });
  return { socket, sub };
}

function rotate(): FakeLiveSocket {
  act(() => sockets.latest().drop(4001));
  const next = sockets.latest();
  act(() => next.open());
  return next;
}

function signIn(queryClient: QueryClient, eventHead = "0"): void {
  const user: AuthenticatedUser = { event_head: eventHead, kind: "user", login: "alice" };
  queryClient.setQueryData(["whoami"], user);
}

test("a drop resumes from the cursor and a missed gap refreshes Dispatch, not GitHub", async () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0);
  const queryClient = newClient();
  const wholeCache = countWholeCacheRefreshes(queryClient);
  const fetches = { checks: 0, issues: 0 };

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
  {
    type: "project.access_changed",
    project: "CORE",
    payload: { project: "CORE", change: "person_removed", visibility: "private" },
    panelRefreshes: true,
  },
  {
    type: "access_group.changed",
    payload: { change: "updated", name: "archive-readers" },
    panelRefreshes: false,
  },
] as const)("$type clears private list reads before their batched refresh", async (access) => {
  jest.useFakeTimers();
  const client = newClient();
  const list = ["issues-across", "alice", "open-rank"];
  const rank = ["issues-across-rank", "alice", ["CORE-1"]];
  const page = ["issues-page-live", "alice", 0, 0];
  const projects = projectsQuery().queryKey;
  const panel = ["project-access", "CORE"];
  const otherPanel = ["project-access", "OTHER"];
  const otherRead = ["issue", "OTHER-1"];
  client.setQueryData(list, { pages: [{ items: [{ key: "CORE-1" }] }], pageParams: [0] });
  client.setQueryData(rank, { order: [{ issue: "CORE-1" }] });
  client.setQueryData(page, { items: [{ key: "CORE-1" }] });
  client.setQueryData(projects, [privateArchive]);
  client.setQueryData(panel, { owner: "previous@example.com" });
  client.setQueryData(otherPanel, { owner: "other@example.com" });
  client.setQueryData(otherRead, { key: "OTHER-1" });
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(client) });
  try {
    const { socket, sub } = openFeed("4", true);
    const { panelRefreshes, ...change } = access;
    const incoming: DispatchEvent = {
      actor: { id: "bob", kind: "user" },
      created_at: "2026-09-23T00:00:00Z",
      id: 5,
      issue_key: null,
      notify: false,
      seq: 5,
      ...change,
    };
    receive(socket, eventFrame(sub, incoming));
    expect(client.getQueryData(list)).toBeUndefined();
    expect(client.getQueryState(rank)).toBeUndefined();
    expect(client.getQueryState(page)).toBeUndefined();
    expect(client.getQueryData(projects)).toBeUndefined();
    expect(client.getQueryState(list)?.isInvalidated).toBe(false);
    expect(client.getQueryState(projects)?.isInvalidated).toBe(false);
    expect(client.getQueryData<{ owner: string }>(panel)).toEqual({ owner: "previous@example.com" });

    await advance(300);
    expect(client.getQueryState(list)?.isInvalidated).toBe(true);
    expect(client.getQueryState(projects)?.isInvalidated).toBe(true);
    expect(client.getQueryState(panel)?.isInvalidated).toBe(panelRefreshes);
    expect(client.getQueryState(otherPanel)?.isInvalidated).toBe(false);
    expect(client.getQueryState(otherRead)?.isInvalidated).toBe(false);
  } finally {
    hook.unmount();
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
    const listKey = ["issues-across", "alice", "open-rank"];
    const rankKey = ["issues-across-rank", "alice", ["CORE-1"]];
    const pageKey = ["issues-page-live", "alice", 0, 0];
    const projectsKey = projectsQuery().queryKey;
    const page = { items: [{ key: "CORE-1" }], offset: 0, limit: 100, total: 1 };
    const list = { pages: [page], pageParams: [0] };
    const rank = { order: [{ issue: "CORE-1" }] };
    const projects = [privateArchive];
    queryClient.setQueryData(listKey, list);
    queryClient.setQueryData(rankKey, rank);
    queryClient.setQueryData(pageKey, page);
    queryClient.setQueryData(projectsKey, projects);
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
    const unsubscribe = new QueryObserver(queryClient, options).subscribe(() => {});
    const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
    try {
      const { socket, sub } = openFeed("5");
      receive(socket, eventFrame(sub, quietEvent(6)), eventFrame(sub, quietEvent(7)));
      await advance(300);
      expect(getInbox).not.toHaveBeenCalled();
      expect(wholeCache.count()).toBe(0);
      expect(queryClient.getQueryData<typeof list>(listKey)).toEqual(list);
      expect(queryClient.getQueryData<typeof rank>(rankKey)).toEqual(rank);
      expect(queryClient.getQueryData<typeof page>(pageKey)).toEqual(page);
      expect(queryClient.getQueryData<Project[]>(projectsKey)).toEqual(projects);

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
      expect(queryClient.getQueryData<typeof list>(listKey)).toEqual(replayComplete ? list : undefined);
      expect(queryClient.getQueryData<typeof rank>(rankKey)).toEqual(replayComplete ? rank : undefined);
      expect(queryClient.getQueryData<typeof page>(pageKey)).toEqual(replayComplete ? page : undefined);
      expect(queryClient.getQueryData<Project[]>(projectsKey)).toEqual(replayComplete ? projects : undefined);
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
    receive(socket, eventFrame(sub, quietEvent(101)), eventFrame(sub, quietEvent(100)));
    const again = rotate();
    expect(again.subscribed("events").resume).toEqual({ since: "101" });
  } finally {
    hook.unmount();
  }
});

test.each(["1800000000000", "3", "0"])(
  "an incomplete replay adopts %s and a second reconnect without events refreshes nothing",
  async (replacement) => {
    jest.useFakeTimers();
    const queryClient = newClient();
    const wholeCache = countWholeCacheRefreshes(queryClient);
    const hook = renderHook(() => useEventFeed({ wholeCacheRefreshMs: 100 }), {
      wrapper: wrapperFor(queryClient),
    });
    try {
      const { socket, sub } = openFeed("5");
      receive(socket, eventFrame(sub, quietEvent(7)));
      await advance(200);
      const restored = rotate();
      expect(restored.subscribed("events").resume).toEqual({ since: "7" });
      receive(restored, {
        type: "events_start",
        sub,
        since: replacement,
        replay_complete: false,
      });
      await advance(200);
      expect(wholeCache.count()).toBe(1);

      const again = rotate();
      const resume = again.subscribed("events").resume;
      receive(again, {
        type: "events_start",
        sub,
        since: replacement,
        replay_complete: resume !== undefined && "since" in resume && resume.since === replacement,
      });
      await advance(200);
      expect(wholeCache.count()).toBe(1);
      expect(resume).toEqual({ since: replacement });
    } finally {
      hook.unmount();
      wholeCache.restore();
      realClock();
    }
  }
);

const advance = (ms: number) => tick(ms, 50);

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
    for (let index = 0; index < 6; index += 1) {
      act(() => sockets.latest().restart());
      await advance(RESTART_RECONNECT_MS);
      openFeed();
      await advance(100 - RESTART_RECONNECT_MS);
    }
    expect(sockets.sockets).toHaveLength(7);
    await advance(500);
    expect(wholeCache.count()).toBe(1);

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
    await queryClient.prefetchQuery(credentialPendingQuery());
    expect(queryClient.getQueryData(credentialPendingQuery().queryKey)).toBeNull();
    hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
    openFeed();

    rotate();
    await advance(150);
    expect(getCredentialPending).toHaveBeenCalledTimes(1);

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

test("ended frames with no events_start back off and cost one refresh once the feed starts", async () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  const wholeCache = countWholeCacheRefreshes(queryClient);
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

test("an incomplete restart clears active and inactive issue lists before their new reads", async () => {
  jest.useFakeTimers();
  const client = newClient({ staleTime: Number.POSITIVE_INFINITY });
  const activeKey = ["issues-across", "alice", "open-rank"];
  const offscreenKey = ["issues-across", "alice", '{"project":["CORE"]}', "filtered"];
  const projectsKey = projectsQuery().queryKey;
  const rankKey = ["issues-across-rank", "alice", ["CORE-1"]];
  const pageKey = ["issues-page-live", "alice", 0, 0];
  const privateReads = [activeKey, offscreenKey, projectsKey, rankKey, pageKey];
  const privatePage = {
    items: [{ key: "CORE-1", title: "Private title" }],
    offset: 0,
    total: 101,
  };
  const previous = { pages: [privatePage], pageParams: [0] };
  const fresh = { pages: [{ items: [], offset: 0, total: 0 }], pageParams: [0] };
  const privateProjects = [privateArchive];
  client.setQueryData(activeKey, previous);
  client.setQueryData(offscreenKey, previous);
  client.setQueryData(projectsKey, privateProjects);
  client.setQueryData(rankKey, { order: [{ issue: "CORE-1" }] });
  client.setQueryData(pageKey, privatePage);

  const previousAnswer = Promise.withResolvers<typeof previous>();
  let staleSignal: AbortSignal | undefined;
  const activeRead = jest
    .fn(async (_context: { signal: AbortSignal }): Promise<typeof previous> => fresh)
    .mockImplementationOnce(({ signal }) => {
      staleSignal = signal;
      return previousAnswer.promise;
    });
  const projectsRead = jest.fn(async (): Promise<Project[]> => []);
  const offscreenRead = jest.fn(async () => fresh);
  const activeOptions = { queryKey: activeKey, queryFn: activeRead, refetchOnWindowFocus: false };
  const offscreenOptions = { queryKey: offscreenKey, queryFn: offscreenRead };
  const hook = renderHook(() => {
    useEventFeed();
    const active = useQuery(activeOptions);
    const projects = useQuery({
      queryKey: projectsKey,
      queryFn: projectsRead,
      refetchOnWindowFocus: false,
    });
    return { active, projects };
  }, { wrapper: wrapperFor(client) });
  const closed = new QueryObserver(client, offscreenOptions);
  try {
    const { socket, sub } = openFeed("30", true);
    const oldRead = hook.result.current.active.refetch();
    expect(staleSignal?.aborted).toBe(false);
    expect(hook.result.current.active.data).toEqual(previous);
    expect(hook.result.current.projects.data).toEqual(privateProjects);
    act(() => focusManager.setFocused(false));
    receive(socket, { type: "ended", reason: "behind", sub });
    expect(socket.subscribed("events").resume).toEqual({ since: "30" });
    receive(socket, { type: "events_start", sub, since: "31", replay_complete: false });

    expect(staleSignal?.aborted).toBe(true);
    for (const key of privateReads) {
      expect(client.getQueryData(key)).toBeUndefined();
    }
    previousAnswer.resolve(previous);
    await oldRead;
    await advance(MIN_REFETCH_INTERVAL_MS);
    expect(activeRead).toHaveBeenCalledTimes(1);
    expect(projectsRead).not.toHaveBeenCalled();
    expect(offscreenRead).not.toHaveBeenCalled();
    for (const key of privateReads) {
      expect(client.getQueryData(key)).toBeUndefined();
    }

    act(() => focusManager.setFocused(true));
    await waitFor(() => expect(hook.result.current.active.data).toEqual(fresh));
    await waitFor(() => expect(hook.result.current.projects.data).toEqual([]));
    expect(activeRead).toHaveBeenCalledTimes(2);
    expect(projectsRead).toHaveBeenCalledTimes(1);
    expect(offscreenRead).not.toHaveBeenCalled();
    const unsubscribe = closed.subscribe(() => {});
    try {
      await waitFor(() => expect(closed.getCurrentResult().data).toEqual(fresh));
      expect(offscreenRead).toHaveBeenCalledTimes(1);
    } finally {
      unsubscribe();
    }
  } finally {
    previousAnswer.resolve(previous);
    hook.unmount();
    focusManager.setFocused(undefined);
    realClock();
  }
});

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
    act(() => signIn(queryClient, "90"));
    const socket = sockets.latest();
    act(() => socket.open());
    expect(socket.subscribed("events").resume).toEqual({ since: "41" });
  } finally {
    hook.unmount();
  }
});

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
    receive(socket, { type: "events_start", sub, since: "0", replay_complete: true });
    expect(rotate().subscribed("events").resume).toEqual({ since: "0" });
  } finally {
    hook.unmount();
  }
});

test("a live plan answer survives an older issue ask read until a later read lands", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  clients.push(client);
  signIn(client);
  const baseEvent = quietEvent(2);
  const event: Extract<DispatchEvent, { type: "ask.answered" }> = {
    ...baseEvent,
    actor: { id: "bob", kind: "user" },
    issue_key: "CORE-1",
    notify: true,
    payload: {
      anchor: {
        artifact_id: "plan-doc",
        block_id: null,
        mark_id: "plan-mark",
        orphaned: false,
        quote: "Publish the notes",
        version: 1,
      },
      answer: { at: baseEvent.created_at, selected: [], text: "Publish them.", user: "bob" },
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: { id: "session-1", kind: "session" },
      block_id: null,
      created_at: baseEvent.created_at,
      edited_at: null,
      id: "plan-ask",
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [],
      question: "Which approach?",
      state: "answered",
      urgency: "med",
    },
    type: "ask.answered",
  };
  const planAsk = { ...event.payload, answer: null, state: "open" as const };
  const pending = issueAsk({ id: "pending-ask" });
  const rows = [planAsk, pending];
  const issueAsks = issueAsksQuery("CORE-1").queryKey;
  const specAsks = issueDocumentAsksQuery("CORE-1", "spec-doc").queryKey;
  const otherIssueAsks = issueAsksQuery("CORE-2").queryKey;
  client.setQueryData(specAsks, [pending]);
  client.setQueryData(otherIssueAsks, []);

  const snapshot = Promise.withResolvers<typeof rows>();
  const olderRead = client.fetchQuery({ queryFn: () => snapshot.promise, queryKey: issueAsks });
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(client) });
  try {
    const { socket, sub } = openFeed("0", true);
    receive(socket, eventFrame(sub, event));
    snapshot.resolve(rows);
    await olderRead;

    expect(client.getQueryData<typeof rows>(issueAsks)).toEqual(rows);
    expect(Array.from(client.askListAnswers(issueAsks)?.keys() ?? [])).toEqual(["plan-ask"]);
    expect(Array.from(client.askListAnswers(specAsks)?.keys() ?? [])).toEqual(["plan-ask"]);
    expect(client.askListAnswers(otherIssueAsks)).toBeUndefined();

    await client.fetchQuery({ queryFn: async () => [event.payload, pending], queryKey: issueAsks });
    expect(client.askListAnswers(issueAsks)).toBeUndefined();
  } finally {
    snapshot.resolve(rows);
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
    releaseAll: () => {
      for (const [load, resolve] of pending) {
        resolve(`list-${load}`);
      }
      pending.clear();
    },
    starts: () => starts,
  };
}

function ListProbe({ list }: { list: DeferredListQuery }): ReactNode {
  useEventFeed();
  const { data } = useQuery({ queryFn: list.queryFn, queryKey: list.key });
  return <p>{data ?? "loading"}</p>;
}

test("an event during a list's first load keeps that load and fetches the list once more after it lands", async () => {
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

    receive(socket, eventFrame(sub, issueUpdated(1, "NEWTITLE")));
    await advance(300);
    expect(list.starts()).toBe(1);

    list.release(1);
    await waitFor(() => expect(page.getByText("list-1")).toBeTruthy());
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

    for (let index = 1; index <= 8; index += 1) {
      receive(socket, eventFrame(sub, issueUpdated(index)));
      await advance(150);
    }
    expect(list.starts()).toBe(1);

    list.release(1);
    await waitFor(() => expect(page.getByText("list-1")).toBeTruthy());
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

    receive(socket, eventFrame(sub, issueUpdated(1)));
    await advance(150);
    view.unmount();
    queryClient.removeQueries({ queryKey: ["issues"] });
    list.release(1);
    await advance(150);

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

    receive(again.socket, eventFrame(again.sub, issueUpdated(2)));
    await waitFor(() => expect(list.starts()).toBe(3));
  } finally {
    realClock();
    view.unmount();
    list.releaseAll();
  }
});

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

    act(() => socket.restart());
    await waitFor(() => expect(sockets.latest()).not.toBe(socket));
    const again = sockets.latest();
    act(() => again.open());
    expect(again.subscribed("events").resume).toEqual({ since: "5" });
    receive(again, { type: "events_start", sub, since: "5", replay_complete: true });
    await advance(400);
    expect(wholeCache.count()).toBe(0);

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
