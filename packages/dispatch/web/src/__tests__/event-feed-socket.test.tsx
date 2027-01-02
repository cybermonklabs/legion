import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import type {
  AuthenticatedUser,
  DispatchEvent,
  LegionIssueResponse,
  LiveServerFrame,
} from "@legion/contracts";
import {
  focusManager,
  notifyManager,
  QueryClient,
  QueryClientProvider,
  type QueryKey,
  QueryObserver,
  useQueries,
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
import { checkInThreadsKey, issueCheckInQuery, threadRemindersQuery } from "../api/check-ins";
import { ApiError, api } from "../api/client";
import { credentialPendingQuery } from "../api/credential-pending";
import { doneIssuesKey } from "../api/done-issues";
import { useEventFeed, WHOLE_CACHE_REFRESH_MS } from "../api/event-feed";
import { legionIssueQuery } from "../api/legion-issue";
import { liveSocketFor } from "../api/live-socket";
import { usePageRead } from "../api/page-error";
import { useReadsOfPins } from "../api/pin-reads";
import {
  GITHUB,
  inboxQuery,
  issueAsksQuery,
  issueDocumentAsksQuery,
  issueTimelineQuery,
  projectsQuery,
} from "../api/queries";
import * as queryClientModule from "../api/query-client";
import { DispatchQueryClient } from "../api/query-client";
import { answerAfterGap, MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../api/query-refresh";
import { issueReferenceCountsQuery } from "../api/reference-reads";
import planningBody from "../features/dashboard/fixtures/legion-issue/planning.json";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { referencesOfKindQuery, referencesQuery } from "../features/refs/reference-queries";
import {
  referencedByCountQuery,
  referencedByPagesQuery,
} from "../features/refs/referenced-by-pages";
import { DeploymentResilience } from "../features/shell/DeploymentResilience";
import { quietConsoleError } from "./act-warnings";
import { realClock, tick } from "./fake-clock";
import {
  errorFrame,
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
  RESTART_RECONNECT_MS,
  snapshotFrame,
} from "./live-socket-harness";
import { asInboxAnswers } from "./network";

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

const checkInReads = [
  issueCheckInQuery("CORE-1").queryKey,
  threadRemindersQuery("CORE-1", "comment-1").queryKey,
  checkInThreadsKey,
];

test("a reconnect with complete replay keeps the check-in and its Inbox rows in place", async () => {
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0);
  const client = newClient();
  for (const key of checkInReads) client.setQueryData(key, "previously readable");
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(client) });
  try {
    const { socket, sub } = openFeed("5", true);
    act(() => socket.drop(1006));
    const shown = checkInReads.map(() => "previously readable");
    expect(checkInReads.map((key) => client.getQueryData(key))).toEqual(shown);

    await waitFor(() => expect(sockets.sockets).toHaveLength(2));
    const restarted = sockets.latest();
    act(() => restarted.open());
    expect(restarted.subscribed("events").resume).toEqual({ since: "5" });
    receive(restarted, { type: "events_start", sub, since: "5", replay_complete: true });
    expect(checkInReads.map((key) => client.getQueryData(key))).toEqual(shown);
  } finally {
    hook.unmount();
    random.mockRestore();
    realClock();
  }
});

test.each(["access change", "access change during a restart"])(
  "%s keeps the drawn Done, Steps and check-in answers until they are read again",
  async (boundary) => {
    jest.useFakeTimers();
    const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
    const keys = [doneIssuesKey("CORE"), ["issue", "CORE-1", "steps"], ...checkInReads];
    const reads = keys.map((queryKey) => {
      const old = Promise.withResolvers<string>();
      const duringRestart = Promise.withResolvers<string>();
      const fresh = Promise.withResolvers<string>();
      let calls = 0;
      queryClient.setQueryData(queryKey, "previously readable");
      const observer = new QueryObserver(queryClient, {
        queryKey,
        queryFn: () => {
          calls += 1;
          if (calls === 1) return old.promise;
          return boundary === "access change during a restart" && calls === 2
            ? duringRestart.promise
            : fresh.promise;
        },
      });
      const stop = observer.subscribe(() => {});
      const pending = observer.refetch();
      return { queryKey, old, duringRestart, fresh, stop, pending, calls: () => calls };
    });
    const issue = ["issue", "CORE-1"];
    queryClient.setQueryData(issue, "still readable");
    const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
    try {
      const { socket, sub } = openFeed("5", true);
      expect(reads.map(({ calls }) => calls())).toEqual(keys.map(() => 1));
      let current = socket;
      if (boundary === "access change during a restart") {
        for (const { old } of reads) old.resolve("previously readable");
        await advance(MIN_REFETCH_INTERVAL_MS);
        current = rotate();
        receive(current, { type: "events_start", sub, since: "6", replay_complete: false });
        await advance(1);
        expect(reads.map(({ calls }) => calls())).toEqual(keys.map(() => 2));
        for (const { queryKey } of reads) {
          expect(queryClient.getQueryData<string>(queryKey)).toBe("previously readable");
        }
      }
      receive(
        current,
        eventFrame(sub, {
          ...quietEvent(7),
          payload: { change: "person_removed", project: "OTHER" },
          project: "OTHER",
          type: "project.access_changed",
        } as DispatchEvent)
      );
      for (const { queryKey, old, duringRestart } of reads) {
        expect(queryClient.getQueryData<string>(queryKey)).toBe("previously readable");
        old.resolve("answer composed before the change");
        duringRestart.resolve("answer composed before the change");
      }
      await advance(MIN_REFETCH_INTERVAL_MS + 300);
      for (const { queryKey, calls, fresh } of reads) {
        expect(calls()).toBe(boundary === "access change during a restart" ? 3 : 2);
        expect(queryClient.getQueryData<string>(queryKey)).toBe(
          "answer composed before the change"
        );
        fresh.resolve("fresh restricted response");
      }
      await advance(1);
      for (const { queryKey } of reads) {
        expect(queryClient.getQueryData<string>(queryKey)).toBe("fresh restricted response");
      }
      expect(queryClient.getQueryData<string>(issue)).toBe("still readable");
    } finally {
      hook.unmount();
      for (const { stop, old, duringRestart, fresh, pending } of reads) {
        stop();
        old.resolve("answer composed before the change");
        duringRestart.resolve("answer composed before the change");
        fresh.resolve("fresh restricted response");
        await pending;
      }
      realClock();
    }
  }
);

test.each(["an ended subscription", "a closed socket"])(
  "%s keeps the access-sensitive answer that a page draws, and reads it again at once",
  async (gap) => {
    jest.useFakeTimers();
    const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
    const key = doneIssuesKey("CORE");
    const old = Promise.withResolvers<string>();
    const replacement = Promise.withResolvers<string>();
    const fetch = jest.fn().mockReturnValueOnce(old.promise).mockReturnValue(replacement.promise);
    queryClient.setQueryData(key, "private work from the earlier grant");
    const observer = new QueryObserver(queryClient, { queryKey: key, queryFn: fetch });
    const stop = observer.subscribe(() => {});
    const pending = observer.refetch();
    const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
    try {
      const { socket, sub } = openFeed("5", true);
      expect(fetch).toHaveBeenCalledTimes(1);
      if (gap === "an ended subscription") {
        receive(socket, { type: "ended", sub, reason: "behind" });
      } else {
        act(() => socket.drop(1006));
      }
      expect(queryClient.getQueryData<string>(key)).toBe("private work from the earlier grant");
      old.resolve("late private work from the earlier grant");
      await advance(MIN_REFETCH_INTERVAL_MS + 300);
      expect(fetch, "the read from before the gap does not stand").toHaveBeenCalledTimes(2);
      replacement.resolve("authorized replacement");
      await advance(10);
      expect(queryClient.getQueryData<string>(key)).toBe("authorized replacement");
    } finally {
      hook.unmount();
      stop();
      old.resolve("late private work from the earlier grant");
      replacement.resolve("authorized replacement");
      await pending;
      queryClient.clear();
      realClock();
    }
  }
);

test("the first answer after a gap and after a replay that is not complete counts as one after a lost connection, and that of an ordinary read or a change of access does not", async () => {
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  const { queryKey } = issueTimelineQuery("CORE-1");
  queryClient.setQueryData(queryKey, { read: 0 });
  let read = 0;
  const observer = new QueryObserver<{ read: number }>(queryClient, {
    queryFn: async () => ({ read: ++read }),
    queryKey: [...queryKey] as QueryKey,
  });
  const answers: boolean[] = [];
  let drawn = 0;
  const stop = observer.subscribe(
    notifyManager.batchCalls(({ data }: { readonly data: { read: number } | undefined }) => {
      if (data === undefined || data.read === drawn) return;
      drawn = data.read;
      answers.push(answerAfterGap(queryClient, queryKey) !== undefined);
    })
  );
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
  const next = async () => {
    const from = answers.length;
    await advance(2 * MIN_REFETCH_INTERVAL_MS + 300);
    return answers.slice(from);
  };
  try {
    openFeed("5", true);
    act(() => sockets.latest().restart());
    expect(await next(), "the gap").toEqual([true]);
    act(() => refreshQueries(queryClient, [{ queryKey }]));
    expect(await next(), "an ordinary read").toEqual([false]);

    await advance(RESTART_RECONNECT_MS);
    const { socket, sub } = openFeed("5", false);
    expect(await next(), "a replay that is not complete, then the whole cache").toEqual([
      true,
      false,
    ]);
    receive(
      socket,
      eventFrame(sub, {
        ...quietEvent(6),
        payload: {},
        type: "project.access_changed",
      } as DispatchEvent)
    );
    const changed = await next();
    expect(changed, "a change of access").toContain(false);
    expect(changed, "a change of access").not.toContain(true);
  } finally {
    hook.unmount();
    stop();
    queryClient.clear();
    realClock();
  }
});

test.each([
  { enabled: true, name: "while Done is open", reads: 1 },
  { enabled: false, name: "on another page", reads: 0 },
])("a gap reads the list of projects again $name: $reads", async ({ enabled, reads }) => {
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  const projects: QueryKey = projectsQuery().queryKey;
  const done = [...doneIssuesKey("CORE"), "page"];
  queryClient.setQueryData(projects, "the list");
  queryClient.setQueryData(done, "the rows");
  const fetch = jest.fn().mockResolvedValue("the list read again");
  const stops = [
    new QueryObserver(queryClient, { queryFn: fetch, queryKey: projects }),
    new QueryObserver(queryClient, {
      enabled,
      queryFn: () => Promise.resolve("the rows read again"),
      queryKey: done,
    }),
  ].map((observer) => observer.subscribe(() => {}));
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
  try {
    const { socket } = openFeed("5", true);
    act(() => socket.drop(1006));
    expect(queryClient.getQueryData<string>(projects)).toBe("the list");
    await advance(MIN_REFETCH_INTERVAL_MS + 300);
    expect(fetch).toHaveBeenCalledTimes(reads);
  } finally {
    hook.unmount();
    for (const stop of stops) stop();
    queryClient.clear();
    realClock();
  }
});

const PLANNING: LegionIssueResponse = planningBody;

async function openRefusedView(queryClient: QueryClient, code: string) {
  jest.useFakeTimers();
  const observed = ["CORE-1", "CORE-2", "CORE-3"].map((key) =>
    new QueryObserver(queryClient, legionIssueQuery(key)).subscribe(() => {})
  );
  const hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
  const { socket, sub } = openFeed("5");
  await advance(50);
  const asked = (issue: string) =>
    socket.subscribes().filter(({ view }) => view.kind === "legion_issue" && view.issue === issue);
  receive(
    socket,
    ...asked("CORE-1").map((frame) => errorFrame(frame.sub, code, "not found")),
    ...asked("CORE-2").map((frame) => snapshotFrame(frame.sub, PLANNING)),
    ...asked("CORE-3").map((frame) => errorFrame(frame.sub, "INVALID_QUERY", "not a query"))
  );
  await advance(200);
  return {
    asked,
    socket,
    stop: () => {
      hook.unmount();
      for (const unsubscribe of observed) unsubscribe();
      realClock();
    },
    sub,
  };
}

test.each([
  { code: "NOT_FOUND", type: "project.access_changed" },
  { code: "PROJECT_NOT_FOUND", type: "access_group.changed" },
])(
  "a batch of $type events asks once more for the live view refused $code, and for no other",
  async ({ code, type }) => {
    const queryClient = newClient();
    const { asked, socket, stop, sub } = await openRefusedView(queryClient, code);
    try {
      const first = asked("CORE-1");
      expect(first).toHaveLength(1);
      const changed = (id: number) => ({ ...quietEvent(id), payload: {}, type });
      receive(socket, eventFrame(sub, changed(6)), eventFrame(sub, changed(7)));
      await advance(200);
      expect(asked("CORE-1")).toEqual([...first, ...first]);
      expect(asked("CORE-2")).toHaveLength(1);
      expect(asked("CORE-3")).toHaveLength(1);

      receive(socket, ...first.map((frame) => snapshotFrame(frame.sub, PLANNING)));
      const shown = queryClient.getQueryState(legionIssueQuery("CORE-1").queryKey);
      expect(shown).toMatchObject({ data: PLANNING, error: null, status: "success" });
      receive(socket, eventFrame(sub, changed(8)));
      await advance(200);
      expect(asked("CORE-1")).toHaveLength(2);
    } finally {
      stop();
    }
  }
);

test.each(["NOT_FOUND", "PROJECT_NOT_FOUND"])(
  "a live view that was shown and then refused %s holds no data until it is asked for again and shown",
  async (code) => {
    const queryClient = newClient();
    const { asked, socket, stop, sub } = await openRefusedView(queryClient, "INVALID_QUERY");
    try {
      const shown = asked("CORE-2");
      const state = () => queryClient.getQueryState(legionIssueQuery("CORE-2").queryKey);
      expect(shown).toHaveLength(1);
      expect(state()).toMatchObject({ data: PLANNING, error: null, status: "success" });

      receive(socket, ...shown.map((frame) => errorFrame(frame.sub, code, "not found")));
      expect(state()).toMatchObject({ error: { code }, status: "error" });
      expect(state()?.data).toBeUndefined();

      const changed = { ...quietEvent(6), payload: {}, type: "project.access_changed" };
      receive(socket, eventFrame(sub, changed));
      await advance(200);
      expect(asked("CORE-2")).toEqual([...shown, ...shown]);
      receive(socket, ...shown.map((frame) => snapshotFrame(frame.sub, PLANNING)));
      expect(state()).toMatchObject({ data: PLANNING, error: null, status: "success" });
    } finally {
      stop();
    }
  }
);

test("a page that missed events asks once more for the live view that it was refused", async () => {
  const { asked, socket, stop, sub } = await openRefusedView(newClient(), "NOT_FOUND");
  try {
    receive(socket, { type: "ended", sub, reason: "dropped" });
    receive(socket, { type: "events_start", sub, since: "9", replay_complete: false });
    await advance(300);
    expect(asked("CORE-1")).toHaveLength(2);
    expect(asked("CORE-2")).toHaveLength(1);
  } finally {
    stop();
  }
});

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

test("a milestone record refreshes its issue without changing the issue log or offering Reload", async () => {
  const event = {
    type: "milestone.recorded",
    notify: false,
    payload: { issue: "CORE-1", id: "first-eval", removed: false },
  };
  expect(await deliverToFeed(event)).toEqual({
    logKept: true,
    refreshed: [["issue", "CORE-1"]],
    reload: false,
  });
});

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

test("a child's status move reads again each open timeline that lists its issue as a child, and no other", async () => {
  jest.useFakeTimers();
  const queryClient = newClient();
  const reads: Record<string, number> = { "OTHER-1": 0, "ROOT-1": 0 };
  const unsubscribes = Object.keys(reads).map((key) =>
    new QueryObserver(queryClient, {
      queryFn: async () => {
        reads[key] += 1;
        return { child_issues: [{ key: key === "ROOT-1" ? "CORE-1" : "CORE-9" }] };
      },
      queryKey: ["issue", key, "timeline"],
    }).subscribe(() => {})
  );
  let hook: { unmount: () => void } | undefined;

  try {
    await waitFor(() => expect(reads).toEqual({ "OTHER-1": 1, "ROOT-1": 1 }));
    await advance(1_200);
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
    await waitFor(() => expect(reads["ROOT-1"]).toBe(2));
    await advance(1_200);
    expect(reads).toEqual({ "OTHER-1": 1, "ROOT-1": 2 });
  } finally {
    realClock();
    hook?.unmount();
    for (const unsubscribe of unsubscribes) {
      unsubscribe();
    }
  }
});

function stepRecorded(id: number): DispatchEvent {
  return {
    actor: { id: "legion", kind: "session" },
    created_at: "2026-09-23T00:00:00Z",
    id,
    issue_key: null,
    notify: false,
    payload: { changed: ["ended_at"], id: `run-${id}`, issue: "CORE-1" },
    project: "",
    seq: 0,
    type: "step.recorded",
  } as unknown as DispatchEvent;
}

test("ten run records in one second on an open timeline read it twice, not ten times", async () => {
  jest.useFakeTimers();
  const queryClient = newClient();
  let reads = 0;
  const unsubscribe = new QueryObserver(queryClient, {
    queryFn: async () => {
      reads += 1;
      return { reads };
    },
    queryKey: ["issue", "CORE-1", "timeline"],
  }).subscribe(() => {});
  let hook: { unmount: () => void } | undefined;

  try {
    await waitFor(() => expect(reads).toBe(1));
    await advance(1_200);
    hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
    const { socket, sub } = openFeed();
    for (let index = 1; index <= 10; index += 1) {
      receive(socket, eventFrame(sub, stepRecorded(index)));
      await advance(100);
    }
    await advance(2_000);
    expect(reads).toBe(3);
  } finally {
    realClock();
    hook?.unmount();
    unsubscribe();
  }
});

function underTimeline(
  type: DispatchEvent["type"],
  payload: Record<string, unknown>,
  extra: Partial<DispatchEvent> = {}
): DispatchEvent {
  return {
    actor: { id: "legion", kind: "session" },
    created_at: "2026-09-23T00:00:00Z",
    id: 7,
    issue_key: "CORE-1",
    notify: false,
    payload,
    project: "CORE",
    seq: 7,
    type,
    ...extra,
  } as unknown as DispatchEvent;
}

async function timelineReadsAfter(events: readonly DispatchEvent[]) {
  jest.useFakeTimers();
  const queryClient = newClient();
  const reads: Record<string, number> = { "CORE-1": 0, "OTHER-1": 0, "ROOT-1": 0 };
  const listed: Record<string, readonly string[]> = {
    "CORE-1": [],
    "OTHER-1": ["CORE-9"],
    "ROOT-1": ["CORE-5", "CORE-1"],
  };
  const unsubscribes = Object.keys(reads).map((key) =>
    new QueryObserver(queryClient, {
      queryFn: async () => {
        reads[key] = (reads[key] ?? 0) + 1;
        return { child_issues: (listed[key] ?? []).map((child) => ({ key: child })) };
      },
      queryKey: ["issue", key, "timeline"],
    }).subscribe(() => {})
  );
  let hook: { unmount: () => void } | undefined;
  try {
    await waitFor(() => expect(reads).toEqual({ "CORE-1": 1, "OTHER-1": 1, "ROOT-1": 1 }));
    await advance(1_200);
    hook = renderHook(() => useEventFeed(), { wrapper: wrapperFor(queryClient) });
    const { socket, sub } = openFeed();
    for (const event of events) {
      receive(socket, eventFrame(sub, event));
      await advance(100);
    }
    await advance(2_400);
    return { ...reads };
  } finally {
    realClock();
    hook?.unmount();
    for (const unsubscribe of unsubscribes) unsubscribe();
  }
}

test("a run, a plan, a title or status change, a close or a document change of an issue reads again each open timeline that lists it at any depth, and no other", async () => {
  const cases: [string, DispatchEvent][] = [
    [
      "run",
      underTimeline(
        "step.recorded",
        { changed: ["ended_at"], id: "run-1", issue: "CORE-1" },
        { issue_key: null, project: "" }
      ),
    ],
    ["plan", underTimeline("plan.recorded", { issue: "CORE-1" }, { issue_key: null })],
    [
      "title",
      underTimeline("issue.updated", {
        ancestors: ["ROOT-1"],
        changed: ["title"],
        key: "CORE-1",
        title: "New",
      }),
    ],
    [
      "status",
      underTimeline("issue.updated", { ancestors: ["ROOT-1"], changed: ["status"], key: "CORE-1" }),
    ],
    [
      "close",
      underTimeline("issue.closed", { ancestors: ["ROOT-1"], changed: ["status"], key: "CORE-1" }),
    ],
    [
      "document",
      underTimeline(
        "artifact.version",
        {
          artifact_id: "plan-doc",
          name: "plan.md",
          version: {
            authors: [{ id: "legion", kind: "session" }],
            created_at: "2026-09-23T00:00:00Z",
            named: false,
            number: 2,
            summary: null,
          },
        },
        { artifact_id: "plan-doc" } as Partial<DispatchEvent>
      ),
    ],
  ];
  const seen: Record<string, Record<string, number>> = {};
  for (const [name, event] of cases) seen[name] = await timelineReadsAfter([event]);
  expect(seen).toEqual(
    Object.fromEntries(cases.map(([name]) => [name, { "CORE-1": 2, "OTHER-1": 1, "ROOT-1": 2 }]))
  );
  expect(
    await timelineReadsAfter([
      underTimeline("issue.updated", {
        ancestors: ["ROOT-1"],
        changed: ["priority"],
        key: "CORE-1",
      }),
    ])
  ).toMatchObject({ "OTHER-1": 1, "ROOT-1": 1 });
});

test("ten run records of an issue in one second read the timeline above it at most three times, as its own timeline", async () => {
  const runs = Array.from({ length: 10 }, (_, index) =>
    underTimeline(
      "step.recorded",
      { changed: ["ended_at"], id: `run-${index}`, issue: "CORE-1" },
      { id: index + 1, issue_key: null, project: "", seq: 0 }
    )
  );
  const reads = await timelineReadsAfter(runs);
  expect(reads["ROOT-1"]).toBeLessThanOrEqual(3);
  expect(reads["ROOT-1"]).toBeGreaterThan(1);
  expect(reads["OTHER-1"]).toBe(1);
});

test("a change of a task's GitHub readiness reads the issue's own timeline again, where a first review that approves clears the waiting mark", async () => {
  expect(
    await timelineReadsAfter([
      underTimeline("workflow.task.github_readiness.changed", {
        head: "abc",
        number: 7,
        repository: "owner/name",
      }),
    ])
  ).toMatchObject({ "CORE-1": 2, "OTHER-1": 1 });
});

test("a native run's end and its result read again each open timeline that lists its issue, a stop by a repository correction reads every timeline, and a handoff reads none above it", async () => {
  const cases: [string, DispatchEvent][] = [
    ["end", underTimeline("workflow.task.changed", { task: "work" })],
    ["result", underTimeline("workflow.report.accepted", { receipt: "receipt-1", run: "run-1" })],
  ];
  const seen: Record<string, Record<string, number>> = {};
  for (const [name, event] of cases) seen[name] = await timelineReadsAfter([event]);
  expect(seen).toEqual(
    Object.fromEntries(cases.map(([name]) => [name, { "CORE-1": 2, "OTHER-1": 1, "ROOT-1": 2 }]))
  );
  expect(
    await timelineReadsAfter([
      underTimeline("issue.updated", { ancestors: ["ROOT-1"], changed: ["repo"], key: "CORE-1" }),
    ])
  ).toEqual({ "CORE-1": 2, "OTHER-1": 2, "ROOT-1": 2 });
  expect(
    await timelineReadsAfter([
      underTimeline("handoff.recorded", { handoff_id: "handoff-1", phase: "test", version: 1 }),
    ])
  ).toEqual({ "CORE-1": 2, "OTHER-1": 1, "ROOT-1": 1 });
});

test("ten native run changes of an issue in one second read the timeline above it at most three times", async () => {
  const changes = Array.from({ length: 10 }, (_, index) =>
    underTimeline(
      "workflow.task.changed",
      { task: `work-${index}` },
      { id: index + 1, seq: index + 1 }
    )
  );
  const reads = await timelineReadsAfter(changes);
  expect(reads["ROOT-1"]).toBeLessThanOrEqual(3);
  expect(reads["ROOT-1"]).toBeGreaterThan(1);
  expect(reads["OTHER-1"]).toBe(1);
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

test("a resume whose replay Dispatch says is complete refreshes nothing and keeps the lists of references, and one that is not refreshes everything and drops them", async () => {
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  const wholeCache = countWholeCacheRefreshes(queryClient);
  const listed = (read: string) => ({ edges: [], node: { id: "CORE-1", kind: "issue" }, read });
  const read = jest.fn(async () => listed("again"));
  const lists = [
    referencedByPagesQuery("dispatch://CORE-1", "details").queryKey,
    referencedByCountQuery("dispatch://CORE-1", "details").queryKey,
    referencesQuery("dispatch://CORE-1/spec#b-1").queryKey,
    referencesOfKindQuery("dispatch://CORE-1", "blocked_by").queryKey,
    issueReferenceCountsQuery("CORE-9").queryKey,
  ].map((queryKey: QueryKey) => {
    queryClient.setQueryData(queryKey, listed("before"));
    const stop = new QueryObserver(queryClient, { queryFn: read, queryKey }).subscribe(() => {});
    return {
      held: () => queryClient.getQueryData<ReturnType<typeof listed>>(queryKey)?.read,
      stop,
    };
  });
  const held = () => lists.map((list) => list.held());
  const hook = renderHook(() => useEventFeed({ wholeCacheRefreshMs: 100 }), {
    wrapper: wrapperFor(queryClient),
  });
  try {
    const { socket, sub } = openFeed("4");
    receive(socket, eventFrame(sub, issueUpdated(5)));
    await advance(150);
    const before = held();
    read.mockClear();

    act(() => socket.restart());
    await waitFor(() => expect(sockets.latest()).not.toBe(socket));
    const again = sockets.latest();
    act(() => again.open());
    expect(again.subscribed("events").resume).toEqual({ since: "5" });
    receive(again, { type: "events_start", sub, since: "5", replay_complete: true });
    await advance(400);
    expect(wholeCache.count()).toBe(0);
    expect(held()).toEqual(before);
    expect(read).not.toHaveBeenCalled();

    act(() => again.restart());
    await waitFor(() => expect(sockets.latest()).not.toBe(again));
    const third = sockets.latest();
    act(() => third.open());
    expect(held()).toEqual(before);
    receive(third, { type: "events_start", sub, since: "2", replay_complete: false });
    expect(held()).toEqual(lists.map(() => undefined));
    await waitFor(() => expect(wholeCache.count()).toBe(1));
    await waitFor(() => expect(held()).toEqual(lists.map(() => "again")));
  } finally {
    hook.unmount();
    for (const { stop } of lists) stop();
    wholeCache.restore();
    realClock();
  }
});

test("a gap with a complete replay forgets no read, and one that is not complete, or a change of access, forgets those that nothing observes", async () => {
  jest.useFakeTimers();
  const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
  const readsOf = (project: string): readonly QueryKey[] => [
    doneIssuesKey(project),
    ["handoffs", `${project}-1`],
    ["events", `${project}-1`, "history"],
    ["issue", `${project}-1`, "steps"],
  ];
  const drawn = readsOf("CORE");
  const undrawn = readsOf("OPS");
  const steps: QueryKey = ["issue", "WEB-1", "steps"];
  const seed = (keys: readonly QueryKey[]) => {
    for (const key of keys) queryClient.setQueryData(key, { pageParams: [null], pages: [[]] });
  };
  seed([...drawn, ...undrawn, steps]);
  const held = (keys: readonly QueryKey[]) =>
    keys.map((key) => queryClient.getQueryData(key) !== undefined);
  const noAnswer = async () => {
    throw new ApiError(503, { code: "UNAVAILABLE" });
  };
  const hook = renderHook(
    () => {
      useEventFeed({ wholeCacheRefreshMs: 100 });
      useQueries({
        queries: [
          ...drawn.map((queryKey) => ({ queryFn: noAnswer, queryKey })),
          { enabled: false, queryFn: noAnswer, queryKey: steps },
        ],
      });
    },
    { wrapper: wrapperFor(queryClient) }
  );
  const all = [true, true, true, true];
  const none = [false, false, false, false];
  const loseAndReturn = async (replayComplete: boolean) => {
    act(() => sockets.latest().restart());
    await advance(RESTART_RECONNECT_MS);
    const { socket, sub } = openFeed("4", replayComplete);
    return { socket, sub };
  };
  try {
    openFeed("4", true);
    await loseAndReturn(true);
    await advance(MIN_REFETCH_INTERVAL_MS * 2);
    expect([held(drawn), held(undrawn)]).toEqual([all, all]);
    expect(drawn.map((key) => queryClient.getQueryState(key)?.status)).toEqual(
      drawn.map(() => "error")
    );

    const { socket, sub } = await loseAndReturn(false);
    expect([held(drawn), held(undrawn)]).toEqual([all, none]);
    expect(held([steps]), "the steps of an open page, which a disabled reader draws").toEqual([
      true,
    ]);
    expect(
      undrawn.map((queryKey) => queryClient.getQueryCache().find({ queryKey })?.isFetched()),
      "a forgotten read counts as loaded"
    ).toEqual(all);
    await advance(MIN_REFETCH_INTERVAL_MS * 2);
    expect(held(drawn)).toEqual(all);
    seed(undrawn);

    receive(
      socket,
      eventFrame(sub, {
        actor: { id: "alice", kind: "user" },
        created_at: "2026-09-09T00:00:00Z",
        id: 5,
        issue_key: null,
        notify: false,
        payload: { change: "person_removed", project: "CORE", visibility: "private" },
        project: "CORE",
        seq: 0,
        type: "project.access_changed",
      } as DispatchEvent)
    );
    expect([held(drawn), held(undrawn), held([steps])]).toEqual([all, none, [true]]);
    await advance(MIN_REFETCH_INTERVAL_MS * 2);
    expect(held(drawn)).toEqual(all);
  } finally {
    hook.unmount();
    realClock();
  }
});

test.each(
  [
    { name: "a list", queryKey: ["handoffs", "CORE-1"] },
    { name: "a pinned message", queryKey: ["issue-message", "CORE-1", "message-1"] },
  ].flatMap((read) =>
    (
      [
        ["failed", 3],
        ["hung", 3],
        ["answered", 2],
      ] as const
    ).map(([outage, sent]) => ({ ...read, outage, sent }))
  )
)(
  "$name whose read $outage in an outage keeps its words, and has sent $sent reads in all once the feed is back",
  async ({ outage, queryKey, sent }) => {
    jest.useFakeTimers();
    const queryClient = newClient({ staleTime: Number.POSITIVE_INFINITY });
    const hung = Promise.withResolvers<string>();
    hung.promise.catch(() => undefined);
    const unavailable = new ApiError(503, { code: "UNAVAILABLE" });
    let away = false;
    let reads = 0;
    const read = async () => {
      reads += 1;
      if (!away || outage === "answered") return `read ${reads}`;
      if (outage === "hung") return hung.promise;
      throw unavailable;
    };
    const hook = renderHook(
      () => {
        useEventFeed();
        const query = useQuery({ queryFn: read, queryKey });
        useReadsOfPins([usePageRead(queryKey, query)]);
        return query.data;
      },
      { wrapper: wrapperFor(queryClient) }
    );
    try {
      openFeed("4", true);
      await advance(MIN_REFETCH_INTERVAL_MS * 2);
      expect(hook.result.current).toBe("read 1");

      away = true;
      act(() => sockets.latest().restart());
      await advance(RESTART_RECONNECT_MS);
      expect(reads).toBe(2);
      expect(hook.result.current).toBe(outage === "answered" ? "read 2" : "read 1");

      away = false;
      openFeed("4", true);
      hung.reject(unavailable);
      await advance(MIN_REFETCH_INTERVAL_MS * 2);
      expect(reads).toBe(sent);
      expect(hook.result.current).toBe(`read ${sent}`);
    } finally {
      hook.unmount();
      realClock();
    }
  }
);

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
    expect(observer.getCurrentResult().data).toEqual(asInboxAnswers([row]));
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
    expect(observer.getCurrentResult().data).toEqual(asInboxAnswers([row]));
    await advance(MIN_REFETCH_INTERVAL_MS * 2);
    expect(read).toHaveBeenCalledTimes(2);
  } finally {
    first.resolve([]);
    stop();
    read.mockRestore();
  }
});
