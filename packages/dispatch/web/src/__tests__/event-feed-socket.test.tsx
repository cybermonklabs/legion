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
import { BATCH_WINDOW_MS, useEventFeed, WHOLE_CACHE_REFRESH_MS } from "../api/event-feed";
import { liveSocketFor } from "../api/live-socket";
import { GITHUB, inboxQuery, issueAsksQuery, issueDocumentAsksQuery } from "../api/queries";
import * as queryClientModule from "../api/query-client";
import { DispatchQueryClient } from "../api/query-client";
import { MIN_REFETCH_INTERVAL_MS } from "../api/query-refresh";
import type { AuthenticatedUser, DispatchEvent, LiveServerFrame } from "../api/types";
import { credentialPendingQuery } from "../features/credentials/pending";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { GitHubLink } from "../features/issue/GitHubLink";
import { Unfurl } from "../features/refs/Unfurl";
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

test.each([
  { replayComplete: true, reads: 1 },
  { replayComplete: false, reads: 2 },
])(
  "a socket resume with replay_complete=$replayComplete rereads GitHub cards once",
  async ({ replayComplete, reads }) => {
    jest.useFakeTimers();
    const random = spyOn(Math, "random").mockReturnValue(0);
    const queryClient = newClient({ staleTime: Infinity });
    const wholeCache = countWholeCacheRefreshes(queryClient);
    let issueReads = 0;
    const pullPath = "repos/Acme/Widgets/pulls/7";
    const checksPath = `repos/Acme/Widgets/commits/${PULL_HEAD}/check-runs?per_page=100&page=1`;
    const runsPath = `repos/Acme/Widgets/actions/runs?head_sha=${PULL_HEAD}&per_page=100&page=1`;
    const unfurlPath = "/repos/acme/widgets/issues/7";
    let unfurlTitle = "Pull request unfurl";
    const answers = {
      [pullPath]: { head: { sha: PULL_HEAD }, state: "open", title: "Ship the header" },
      [checksPath]: { check_runs: [] },
      [runsPath]: { total_count: 0, workflow_runs: [] },
    };
    const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
      if (path === unfurlPath) return Response.json({ title: unfurlTitle });
      if (!Object.hasOwn(answers, path)) throw new Error(`Unexpected GitHub read: ${path}`);
      return Response.json(answers[path]);
    });
    const pathsRead = () => githubRest.mock.calls.map(([path]) => path).sort();

    function Probe(): ReactNode {
      useEventFeed();
      useQuery({
        queryFn: async () => ++issueReads,
        queryKey: ["issues", "project", "CORE"],
      });
      return (
        <>
          <GitHubLink link={{ kind: "github_pr", url: PULL_URL }} />
          <Unfurl body={PULL_URL} />
        </>
      );
    }

    const view = render(
      <QueryClientProvider client={queryClient}>
        <Probe />
      </QueryClientProvider>
    );
    try {
      const cards = within(view.container);
      await cards.findByText("checks: no checks yet");
      await cards.findByText("Pull request unfurl");
      const initialPaths = [pullPath, checksPath, runsPath, unfurlPath].sort();
      expect(pathsRead()).toEqual(initialPaths);
      expect(issueReads).toBe(1);
      const { socket, sub } = openFeed("6");
      receive(socket, eventFrame(sub, quietEvent(7)));
      await advance(150);
      expect(wholeCache.count()).toBe(0);
      expect(pathsRead()).toEqual(initialPaths);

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
      unfurlTitle = "Title changed while the socket was away";
      receive(again, {
        type: "events_start",
        sub,
        since: replayComplete ? "7" : "3",
        replay_complete: replayComplete,
      });
      await advance(1_200);
      expect(wholeCache.count()).toBe(reads - 1);
      expect(issueReads).toBe(reads);
      expect(pathsRead()).toEqual(initialPaths);
      await advance(30_000);
      const expectedPaths = [...initialPaths, ...initialPaths].sort();
      expect(pathsRead()).toEqual(expectedPaths);
      expect(cards.getByText(unfurlTitle)).toBeDefined();
      await advance(WHOLE_CACHE_REFRESH_MS);
      expect(pathsRead()).toEqual(expectedPaths);
      if (replayComplete) {
        unfurlTitle = "Pull request title from replay";
        const finalized = { ...pullRequestEvents[1], id: 8, seq: 8 };
        receive(again, eventFrame(sub, finalized));
        await advance(1_200);
        expect(pathsRead()).toEqual(expectedPaths);
        receive(again, { type: "heartbeat" });
        await advance(30_000);
        expect(cards.getByText(unfurlTitle)).toBeDefined();
        expect(pathsRead()).toEqual([...expectedPaths, pullPath, unfurlPath].sort());
        expect(wholeCache.count()).toBe(0);
      }
    } finally {
      view.unmount();
      random.mockRestore();
      githubRest.mockRestore();
      wholeCache.restore();
      realClock();
    }
  }
);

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

const PULL_URL = "https://GitHub.com/Acme/Widgets/pull/7/?tab=overview#heading";
const PULL_HEAD = "a".repeat(40);
const NEXT_PULL_HEAD = "b".repeat(40);

function GitHubFeed({ children }: { children: ReactNode }): ReactNode {
  useEventFeed();
  return children;
}

function checkChanged(
  id: number,
  repo: string,
  head: string,
  number: number
): Extract<DispatchEvent, { type: "check.state_changed" }> {
  return {
    ...issueUpdated(id),
    type: "check.state_changed",
    payload: {
      issue: "CORE-1",
      check_artifact_id: null,
      repo,
      head,
      pull_requests: [number],
      checks: [],
      check: null,
      check_version: null,
      state: null,
      reason: "",
      roles: [],
      results: [],
      ci_case: "",
      serial: id,
    },
  };
}

test("a durable check event discovers a new pull head and shares the current head's reread", async () => {
  jest.useFakeTimers();
  const client = newClient({ staleTime: Infinity });
  let head = PULL_HEAD;
  let conclusion: string | null = null;
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
    if (path === "repos/Acme/Widgets/pulls/7") {
      return Response.json({ head: { sha: head }, state: "open", title: "Ship the header" });
    }
    if (path.startsWith("repos/Acme/Widgets/commits/")) {
      return Response.json({
        check_runs: [
          {
            id: 1,
            name: "build",
            status: conclusion === null ? "in_progress" : "completed",
            conclusion,
          },
        ],
      });
    }
    if (path.startsWith("repos/Acme/Widgets/actions/runs?")) {
      return Response.json({ total_count: 0, workflow_runs: [] });
    }
    throw new Error(`Unexpected GitHub read: ${path}`);
  });
  const view = render(
    <QueryClientProvider client={client}>
      <GitHubFeed>
        <GitHubLink link={{ kind: "github_pr", url: PULL_URL }} />
      </GitHubFeed>
    </QueryClientProvider>
  );
  try {
    const card = within(view.container);
    await card.findByText("checks: pending");
    expect(githubRest).toHaveBeenCalledTimes(3);
    const { socket, sub } = openFeed();
    conclusion = "failure";

    receive(
      socket,
      eventFrame(sub, checkChanged(1, "another/widgets", PULL_HEAD, 7)),
      eventFrame(sub, checkChanged(2, "acme/widgets", PULL_HEAD, 8))
    );
    await advance(1_200);
    expect(githubRest).toHaveBeenCalledTimes(3);
    expect(card.getByText("checks: pending")).toBeDefined();

    receive(socket, eventFrame(sub, checkChanged(3, "acme/widgets", PULL_HEAD, 7)));
    await advance(1_200);
    expect(githubRest).toHaveBeenCalledTimes(3);
    expect(card.getByText("checks: pending")).toBeDefined();

    githubRest.mockClear();
    head = NEXT_PULL_HEAD;
    conclusion = "success";
    receive(socket, eventFrame(sub, checkChanged(4, "acme/widgets", NEXT_PULL_HEAD, 7)));
    await advance(1_200);
    expect(githubRest).not.toHaveBeenCalled();
    await advance(30_000);
    expect(githubRest.mock.calls.map(([path]) => path)).toEqual([
      "repos/Acme/Widgets/pulls/7",
      `repos/Acme/Widgets/commits/${NEXT_PULL_HEAD}/check-runs?per_page=100&page=1`,
      `repos/Acme/Widgets/actions/runs?head_sha=${NEXT_PULL_HEAD}&per_page=100&page=1`,
    ]);
    expect(
      githubRest.mock.calls.slice(1).map(([, init]) => init?.headers?.["Cache-Control"])
    ).toEqual([undefined, undefined]);
    expect(card.getByText("checks: success")).toBeDefined();
  } finally {
    view.unmount();
    githubRest.mockRestore();
    realClock();
  }
});

test.each([
  { when: "before the event batch flushes", flushedBeforeReply: false },
  { when: "after the event batch flushes", flushedBeforeReply: true },
])(
  "a held pull read sends one check pair when it finds the head an event names $when",
  async ({ flushedBeforeReply }) => {
    jest.useFakeTimers();
    const client = newClient({ staleTime: Infinity });
    const heldPull = Promise.withResolvers<Response>();
    const pullPath = "repos/Acme/Widgets/pulls/7";
    const checkPath = `repos/Acme/Widgets/commits/${NEXT_PULL_HEAD}/check-runs?per_page=100&page=1`;
    const workflowPath = `repos/Acme/Widgets/actions/runs?head_sha=${NEXT_PULL_HEAD}&per_page=100&page=1`;
    const pull = { head: { sha: NEXT_PULL_HEAD }, state: "open", title: "Ship the header" };
    const githubRest = spyOn(api, "githubRest")
      .mockReturnValueOnce(heldPull.promise)
      .mockImplementation(async (path) => {
        if (path === pullPath) return Response.json(pull);
        if (path === checkPath) {
          return Response.json({
            check_runs: [
              {
                id: 1,
                name: "build",
                status: "completed",
                conclusion: "success",
              },
            ],
          });
        }
        if (path === workflowPath) return Response.json({ total_count: 0, workflow_runs: [] });
        throw new Error(`Unexpected GitHub read: ${path}`);
      });
    const view = render(
      <QueryClientProvider client={client}>
        <GitHubFeed>
          <GitHubLink link={{ kind: "github_pr", url: PULL_URL }} />
        </GitHubFeed>
      </QueryClientProvider>
    );
    try {
      await advance(0);
      expect(githubRest.mock.calls).toEqual([
        [pullPath, { headers: { "Cache-Control": "no-cache" } }],
      ]);
      const { socket, sub } = openFeed();
      receive(socket, eventFrame(sub, checkChanged(1, "acme/widgets", NEXT_PULL_HEAD, 7)));
      if (flushedBeforeReply) await advance(1_200);
      expect(githubRest.mock.calls).toEqual([
        [pullPath, { headers: { "Cache-Control": "no-cache" } }],
      ]);

      await act(async () => {
        heldPull.resolve(Response.json(pull));
      });
      const checkListReads = () =>
        githubRest.mock.calls.filter(([path]) => path === checkPath || path === workflowPath);
      if (!flushedBeforeReply) {
        await advance(BATCH_WINDOW_MS - 1);
        expect(within(view.container).getByText("checks: success")).toBeDefined();
        expect(checkListReads()).toHaveLength(2);
      }
      await advance(1_200);
      const reads = checkListReads().map(([path, init]) => [
        path,
        init?.headers?.["Cache-Control"],
      ]);
      const pair = [
        [checkPath, undefined],
        [workflowPath, undefined],
      ];
      expect(reads).toEqual(pair);
      expect(within(view.container).getByText("checks: success")).toBeDefined();
    } finally {
      view.unmount();
      githubRest.mockRestore();
      realClock();
    }
  }
);

test("a failed first check read revalidates conditionally at the next recovery deadline", async () => {
  jest.useFakeTimers();
  const client = newClient({ staleTime: Infinity });
  const heldChecks = Promise.withResolvers<Response>();
  const pullPath = "repos/Acme/Widgets/pulls/7";
  const checkPath = `repos/Acme/Widgets/commits/${PULL_HEAD}/check-runs?per_page=100&page=1`;
  const workflowPath = `repos/Acme/Widgets/actions/runs?head_sha=${PULL_HEAD}&per_page=100&page=1`;
  let firstCheckAt = 0;
  let firstRetryAt: number | undefined;
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
    if (path === pullPath) {
      return Response.json({ head: { sha: PULL_HEAD }, state: "open", title: "Ship the header" });
    }
    if (path === checkPath) {
      if (firstCheckAt === 0) {
        firstCheckAt = Date.now();
        return heldChecks.promise;
      }
      firstRetryAt ??= Date.now();
      return Response.json({
        check_runs: [{ id: 1, name: "build", status: "completed", conclusion: "success" }],
      });
    }
    if (path === workflowPath) return Response.json({ total_count: 0, workflow_runs: [] });
    throw new Error(`Unexpected GitHub read: ${path}`);
  });
  const listReads = () =>
    githubRest.mock.calls.filter(([path]) => path === checkPath || path === workflowPath);
  const view = render(
    <QueryClientProvider client={client}>
      <GitHubFeed>
        <GitHubLink link={{ kind: "github_pr", url: PULL_URL }} />
      </GitHubFeed>
    </QueryClientProvider>
  );
  try {
    await advance(100);
    expect(githubRest.mock.calls.map(([path]) => path)).toEqual([pullPath, checkPath]);
    const { socket, sub } = openFeed();
    receive(socket, eventFrame(sub, checkChanged(1, "acme/widgets", PULL_HEAD, 7)));
    await advance(10_000);
    expect(listReads().map(([path]) => path)).toEqual([checkPath]);

    await act(async () => {
      heldChecks.reject(new Error("The first check-runs request failed"));
    });
    expect(firstCheckAt).toBeGreaterThan(0);
    await advance(firstCheckAt + 299_000 - Date.now());
    expect(listReads().map(([path]) => path)).toEqual([checkPath]);
    await advance(2_000);
    expect(firstRetryAt).toBeGreaterThanOrEqual(firstCheckAt + 299_000);
    expect(firstRetryAt).toBeLessThanOrEqual(firstCheckAt + 301_000);
    const recoveryReads = listReads()
      .slice(1)
      .map(([path, init]) => [path, init?.headers?.["Cache-Control"]]);
    expect(recoveryReads).toEqual([
      [checkPath, "no-cache"],
      [workflowPath, "no-cache"],
    ]);
    expect(within(view.container).getByText("checks: success")).toBeDefined();
  } finally {
    view.unmount();
    githubRest.mockRestore();
    realClock();
  }
});

test("a fork check event discovers new heads for the two named parent pulls only", async () => {
  jest.useFakeTimers();
  const client = newClient({ staleTime: Infinity });
  const cardsByPath = [
    ["Acme/Widgets", 7],
    ["Acme/Widgets", 8],
    ["Fork/Widgets", 7],
  ] as const;
  const pullPaths = cardsByPath.map(([repo, number]) => `repos/${repo}/pulls/${number}`);
  let parentHead = PULL_HEAD;
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
    if (pullPaths.includes(path)) {
      const sha = path === pullPaths[2] ? PULL_HEAD : parentHead;
      return Response.json({ head: { sha }, state: "open", title: path });
    }
    if (path.includes("/check-runs?")) return Response.json({ check_runs: [] });
    if (path.includes("/actions/runs?"))
      return Response.json({ total_count: 0, workflow_runs: [] });
    throw new Error(`Unexpected GitHub read: ${path}`);
  });
  const readsOf = (path: string) => githubRest.mock.calls.filter(([read]) => read === path).length;
  const view = render(
    <QueryClientProvider client={client}>
      <GitHubFeed>
        {cardsByPath.map(([repo, number]) => {
          const url = `https://github.com/${repo}/pull/${number}`;
          return <GitHubLink key={url} link={{ kind: "github_pr", url }} />;
        })}
      </GitHubFeed>
    </QueryClientProvider>
  );
  try {
    const cards = within(view.container);
    await waitFor(() => expect(cards.getAllByText("checks: no checks yet")).toHaveLength(3));
    expect(pullPaths.map(readsOf)).toEqual([1, 1, 1]);
    githubRest.mockClear();
    const { socket, sub } = openFeed();
    parentHead = NEXT_PULL_HEAD;
    const check = checkChanged(1, "fork/widgets", NEXT_PULL_HEAD, 7);
    const payload = {
      ...check.payload,
      pull_requests: [7, 8],
      pull_request_refs: [
        { repo: "acme/widgets", number: 7 },
        { repo: "ACME/WIDGETS", number: 8 },
      ],
    };
    const event = { ...check, payload };
    receive(socket, eventFrame(sub, event));
    await advance(1_200);
    expect(pullPaths.map(readsOf)).toEqual([0, 0, 0]);
    await advance(30_000);
    expect(pullPaths.map(readsOf)).toEqual([1, 1, 0]);
    expect(
      readsOf(`repos/Acme/Widgets/commits/${NEXT_PULL_HEAD}/check-runs?per_page=100&page=1`)
    ).toBe(2);
    expect(
      readsOf(`repos/Fork/Widgets/commits/${NEXT_PULL_HEAD}/check-runs?per_page=100&page=1`)
    ).toBe(0);
  } finally {
    view.unmount();
    githubRest.mockRestore();
    realClock();
  }
});

test("a lifecycle event rereads an unfurl after its earlier read settles", async () => {
  jest.useFakeTimers();
  const client = newClient({ staleTime: Infinity });
  const path = "/repos/acme/widgets/issues/7";
  const first = Promise.withResolvers<Response>();
  const githubRest = spyOn(api, "githubRest")
    .mockReturnValueOnce(first.promise)
    .mockResolvedValue(Response.json({ title: "After finalization" }));
  const view = render(
    <QueryClientProvider client={client}>
      <GitHubFeed>
        <Unfurl body={PULL_URL} />
      </GitHubFeed>
    </QueryClientProvider>
  );
  try {
    await advance(0);
    expect(githubRest.mock.calls).toEqual([[path, { headers: { "Cache-Control": "no-cache" } }]]);
    const { socket, sub } = openFeed();
    receive(socket, eventFrame(sub, pullRequestEvents[1]));
    await advance(1_200);
    expect(githubRest).toHaveBeenCalledTimes(1);
    first.resolve(Response.json({ title: "Before finalization" }));
    await advance(1_200);
    expect(githubRest).toHaveBeenCalledTimes(1);
    await advance(30_000);
    expect(within(view.container).getByText("After finalization")).toBeDefined();
    expect(githubRest.mock.calls[1]?.[1]?.headers).toEqual({ "Cache-Control": "no-cache" });
  } finally {
    view.unmount();
    githubRest.mockRestore();
    realClock();
  }
});

const pullRequestEvents = [
  {
    ...issueUpdated(1),
    type: "issue.pull_request_closed",
    payload: {
      repo: "acme/widgets",
      number: 7,
      url: "https://github.com/acme/widgets/pull/7",
      rule: "done",
      status: "done",
      since: "2026-09-23T00:00:00Z",
      comment_id: 1,
      comment_url: "https://github.com/acme/widgets/pull/7#issuecomment-1",
    },
  },
  {
    ...issueUpdated(1),
    type: "pull_request.finalized",
    payload: {
      repository: "acme/widgets",
      number: 7,
      head: PULL_HEAD,
      merge: NEXT_PULL_HEAD,
      state: "merged",
      base: "main",
      protected: true,
    },
  },
  {
    ...issueUpdated(1),
    type: "issue.pull_request_attribution_changed",
    payload: {
      repo: "acme/widgets",
      number: 7,
      url: "https://github.com/acme/widgets/pull/7",
      from: "CORE-1",
      to: null,
      source: "webhook",
      reason: "pull request attribution removed",
    },
  },
] as const satisfies readonly DispatchEvent[];

for (const event of pullRequestEvents) {
  test(`${event.type} refreshes the matching pull request link and unfurl`, async () => {
    jest.useFakeTimers();
    const client = newClient({ staleTime: Infinity });
    let updated = false;
    const attribution = event.type === "issue.pull_request_attribution_changed";
    const otherPull = "https://github.com/Other/Repo/pull/9";
    const pullPath = "repos/Acme/Widgets/pulls/7";
    const unfurlPath = "/repos/acme/widgets/issues/7";
    const merged = event.type === "pull_request.finalized";
    const githubRest = spyOn(api, "githubRest").mockImplementation(async (path, init) => {
      if (path === pullPath) {
        const stored =
          event.type === "issue.pull_request_closed" &&
          (!updated || init?.headers?.["Cache-Control"] !== "no-cache");
        const fresh = updated && !stored;
        return Response.json(
          {
            title: fresh ? "Updated pull request link" : "Original pull request link",
            state: fresh && !attribution ? "closed" : "open",
            merged: fresh && merged,
          },
          stored ? { headers: { "X-Dispatch-Source": "stored" } } : undefined
        );
      }
      if (path === unfurlPath) {
        return Response.json({
          title: updated ? "Updated pull request unfurl" : "Original pull request unfurl",
        });
      }
      if (path === "repos/Other/Repo/pulls/9") {
        return Response.json({ title: "Unrelated pull request link", state: "open" });
      }
      if (path === "/repos/other/repo/issues/9") {
        return Response.json({ title: "Unrelated pull request unfurl" });
      }
      throw new Error(`Unexpected GitHub read: ${path}`);
    });
    const view = render(
      <QueryClientProvider client={client}>
        <GitHubFeed>
          <GitHubLink link={{ kind: "github_pr", url: PULL_URL }} />
          <Unfurl body={PULL_URL} />
          <GitHubLink link={{ kind: "github_pr", url: otherPull }} />
          <Unfurl body={otherPull} />
        </GitHubFeed>
      </QueryClientProvider>
    );
    try {
      const cards = within(view.container);
      await cards.findByText("Original pull request link");
      await cards.findByText("Original pull request unfurl");
      await cards.findByText("Unrelated pull request link");
      await cards.findByText("Unrelated pull request unfurl");
      expect(githubRest).toHaveBeenCalledTimes(4);
      expect(githubRest.mock.calls.every(([, init]) => !init?.headers?.["X-Dispatch-Source"])).toBe(
        true
      );
      githubRest.mockClear();
      const { socket, sub } = openFeed();

      updated = true;
      receive(socket, eventFrame(sub, event));
      await advance(1_200);
      expect(githubRest).not.toHaveBeenCalled();
      await advance(30_000);
      expect(githubRest.mock.calls.map(([path]) => path).sort()).toEqual([unfurlPath, pullPath]);
      expect(cards.getByText("Updated pull request link")).toBeDefined();
      if (!attribution) expect(cards.getByText(merged ? "merged" : "closed")).toBeDefined();
      expect(cards.getByText("Updated pull request unfurl")).toBeDefined();
      for (const [, init] of githubRest.mock.calls) {
        expect(init?.headers?.["Cache-Control"]).toBe("no-cache");
      }
    } finally {
      view.unmount();
      githubRest.mockRestore();
      realClock();
    }
  });
}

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
  let githubReads = 0;
  const hook = renderHook(
    () => {
      useEventFeed();
      useQuery({
        meta: GITHUB.meta,
        queryFn: async () => ++githubReads,
        queryKey: ["github-link", PULL_URL],
      });
    },
    { wrapper: wrapperFor(queryClient) }
  );
  try {
    await waitFor(() => expect(githubReads).toBe(1));
    openFeed();
    for (let index = 0; index < 6; index += 1) {
      act(() => sockets.latest().restart());
      await advance(RESTART_RECONNECT_MS);
      openFeed();
      await advance(100 - RESTART_RECONNECT_MS);
    }
    expect(sockets.sockets).toHaveLength(7);
    await advance(MIN_REFETCH_INTERVAL_MS);
    expect(wholeCache.count()).toBe(1);
    expect(githubReads).toBe(2);

    await advance(WHOLE_CACHE_REFRESH_MS);
    expect(wholeCache.count()).toBe(2);
    await advance(500);
    expect(wholeCache.count()).toBe(2);
    expect(githubReads).toBe(3);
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

// GitHub card recovery comparison. Keep this block runnable on the merge base.
const recoveryLink = "https://github.com/Acme/Widgets/pull/7";
const recoveryHead = "a".repeat(40);
const recoveryNextHead = "b".repeat(40);
const recoveryCases = [
  {
    name: "CI starts after an empty answer and fails",
    move: true,
    empty: true,
    outcome: "failure",
  },
  { name: "CI finishes without a Dispatch check event", pending: true, outcome: "success" },
  {
    name: "a new head takes five seconds to reach GitHub",
    move: true,
    delay: true,
    outcome: "success",
  },
  {
    name: "a finalized pull stays open for five seconds",
    close: true,
    delay: true,
    outcome: "merged",
  },
  { name: "a pull merges without a finalized event", close: true, signal: true, outcome: "merged" },
  { name: "the first finalized-event read fails", close: true, failPull: true, outcome: "merged" },
  {
    name: "the first event check-list read fails",
    pending: true,
    failChecks: true,
    outcome: "success",
  },
  { name: "a kept answer carries Age", age: true, outcome: "Merged title" },
  { name: "twenty check updates during one CI run", busy: true, outcome: "success" },
] satisfies readonly RecoveryCase[];

interface RecoveryCase {
  readonly name: string;
  readonly move?: boolean;
  readonly empty?: boolean;
  readonly pending?: boolean;
  readonly delay?: boolean;
  readonly close?: boolean;
  readonly signal?: boolean;
  readonly failPull?: boolean;
  readonly failChecks?: boolean;
  readonly age?: boolean;
  readonly busy?: boolean;
  readonly outcome: string;
}

function recoveryCheckEvent(head: string): DispatchEvent {
  return {
    ...issueUpdated(1),
    type: "check.state_changed",
    payload: {
      issue: "CORE-1",
      check_artifact_id: null,
      repo: "acme/widgets",
      head,
      pull_requests: [7],
      checks: [],
      check: null,
      check_version: null,
      state: null,
      reason: "",
      roles: [],
      results: [],
      ci_case: "",
      serial: 1,
    },
  };
}

function recoveryFinalizedEvent(): DispatchEvent {
  return {
    ...issueUpdated(1),
    type: "pull_request.finalized",
    payload: {
      repository: "acme/widgets",
      number: 7,
      head: recoveryHead,
      merge: recoveryNextHead,
      state: "merged",
      base: "main",
      protected: true,
    },
  };
}

for (const row of recoveryCases as readonly RecoveryCase[]) {
  test(`GitHub card recovers: ${row.name}`, async () => {
    jest.useFakeTimers();
    const fixedFocus = focusManager.isFocused();
    focusManager.setFocused(true);
    const client = newClient({ staleTime: 30_000 });
    const start = Date.now();
    const triggerAt = 2_000;
    const pullPath = "repos/Acme/Widgets/pulls/7";
    const proxyCache = new Map<string, { at: number; body: string }>();
    let deliveredFailure = false;
    let deliveredAge = false;
    let reachedHead: string = recoveryHead;
    const githubRest = spyOn(api, "githubRest").mockImplementation(async (path, init) => {
      const now = Date.now() - start;
      const afterEvent = now >= triggerAt;
      const afterDelay = now >= triggerAt + 5_000;
      const afterCI = now >= triggerAt + 9_000;
      const finished = row.busy ? now >= triggerAt + 100_000 : afterCI;
      const readsPull = path === pullPath;
      const head =
        row.move && afterEvent && (!row.delay || afterDelay) ? recoveryNextHead : recoveryHead;
      const merged = row.age || (row.close && afterEvent && (!row.delay || afterDelay));
      let body: object;
      if (readsPull) {
        body = {
          head: { sha: head },
          state: merged ? "closed" : "open",
          merged: Boolean(merged),
          title: merged && (!row.age || afterEvent) ? "Merged title" : "Original title",
        };
      } else if (path.includes("/check-runs?")) {
        const atNewHead = path.includes(recoveryNextHead);
        const pending = ((row.move && !atNewHead) || row.pending || row.busy) && !finished;
        const conclusion = row.empty && atNewHead ? "failure" : "success";
        const check = {
          id: 1,
          name: "build",
          status: pending ? "in_progress" : "completed",
          conclusion: pending ? null : conclusion,
        };
        body = { check_runs: row.empty && atNewHead && !afterCI ? [] : [check] };
      } else if (path.includes("/actions/runs?")) {
        body = { workflow_runs: [] };
      } else {
        throw new Error(`Unexpected GitHub read: ${path}`);
      }
      const held = proxyCache.get(path);
      if (
        held !== undefined &&
        now - held.at < 15_000 &&
        init?.headers?.["Cache-Control"] !== "no-cache"
      ) {
        return new Response(held.body);
      }
      if (
        afterEvent &&
        !deliveredFailure &&
        ((readsPull && row.failPull) || (path.includes("/check-runs?") && row.failChecks))
      ) {
        deliveredFailure = true;
        throw new Error("simulated GitHub read failure");
      }
      if (afterEvent && readsPull && row.age && held !== undefined && !deliveredAge) {
        deliveredAge = true;
        return new Response(held.body, { headers: { Age: "60" } });
      }
      const encoded = JSON.stringify(body);
      proxyCache.set(path, { at: now, body: encoded });
      if (readsPull) reachedHead = head;
      return new Response(encoded);
    });
    function Card(): ReactNode {
      useEventFeed();
      return <GitHubLink link={{ kind: "github_pr", url: recoveryLink }} />;
    }
    const view = render(
      <QueryClientProvider client={client}>
        <Card />
      </QueryClientProvider>
    );
    const consoleError = quietConsoleError();
    try {
      const { socket, sub } = openFeed();
      const signal = (head: string, state?: "merged") =>
        receive(socket, {
          type: "github_head_changed",
          sub,
          repo: "acme/widgets",
          head,
          number: 7,
          ...(state && { state }),
        });
      await tick(triggerAt, 50);
      if (row.signal) {
        signal(recoveryHead, "merged");
      } else if (row.close || row.age) {
        receive(socket, eventFrame(sub, recoveryFinalizedEvent()));
      } else if (row.failChecks) {
        proxyCache.clear();
        signal(recoveryHead);
      } else if (row.move) {
        receive(socket, eventFrame(sub, recoveryCheckEvent(recoveryNextHead)));
      }
      await tick(2_000, 50);
      const early = view.container.textContent ?? "";
      for (let elapsed = triggerAt + 2_000; elapsed < 600_000; elapsed += 5_000) {
        receive(socket, { type: "heartbeat" });
        // Two CI writes per coalesced signal, twenty changes in all over this run.
        if (row.busy && elapsed >= 14_000 && elapsed <= 104_000 && elapsed % 10_000 === 4_000) {
          signal(recoveryHead);
        }
        await tick(Math.min(5_000, 600_000 - elapsed), 250);
      }
      const end = view.container.textContent ?? "";
      expect(end).toContain(row.close || row.age ? row.outcome : `checks: ${row.outcome}`);
      if (row.failChecks) expect(deliveredFailure).toBe(true);
      if (row.move) expect(reachedHead).toBe(recoveryNextHead);
      if (row.failPull) expect(early).toContain("Original title");
      if (row.empty) expect(early).not.toContain("checks: success");
    } finally {
      view.unmount();
      consoleError.mockRestore();
      githubRest.mockRestore();
      focusManager.setFocused(fixedFocus);
      realClock();
    }
  });
}
// End GitHub card recovery comparison.
