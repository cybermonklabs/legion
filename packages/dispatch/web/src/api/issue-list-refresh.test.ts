import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import type { DispatchEvent, IssueSummary } from "@legion/contracts";
import {
  QueryClientProvider,
  type QueryKey,
  QueryObserver,
  type QueryObserverOptions,
} from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { issueListAnswer } from "../__tests__/issue-list-answers";
import { issueSummary } from "../__tests__/issue-picks";
import { installFakeLiveSockets } from "../__tests__/live-socket-harness";
import { inIssueListOrder } from "../lib/issue-order";
import { api } from "./client";
import { useEventFeed } from "./event-feed";
import { eventRefreshTargets } from "./event-refresh";
import { everyIssue, type IssueFilters } from "./issue-pages";
import { documentIssueQuery } from "./issue-query";
import { liveSocketFor } from "./live-socket";
import { routeUrl } from "./paths";
import { advancesIssuesQuery, projectIssuesQuery } from "./queries";
import { DispatchQueryClient } from "./query-client";
import { refreshQueries, trackQueryFetches, WHOLE_REREAD_INTERVAL_MS } from "./query-refresh";
import { backgroundRead, claimAhead, limitBackgroundReads, readingAs } from "./read-purpose";

const PRIORITY = "faster-pages";

let server: IssueSummary[] = [];
let wholeMs = 20;
let namedMs = 20;
let pageCap = 250;
let failing: (key: readonly string[]) => boolean = () => false;
let wholes: number[] = [];
let named: string[][] = [];
const stops: (() => void)[] = [];

const numbered = (number: number, over: Partial<IssueSummary> = {}): IssueSummary => ({
  ...issueSummary,
  created_at: new Date(Date.UTC(2026, 8, 9) + number * 1_000).toISOString(),
  key: `CORE-${number}`,
  rank: `U${String(number).padStart(4, "0")}`,
  title: `Issue ${number}`,
  ...over,
});

const rowsTo = (count: number): IssueSummary[] =>
  Array.from({ length: count }, (_, index) => numbered(index + 1));

const closedRow = { closed_at: "2026-09-10T00:00:00Z", status: "done" } as const;

function write(key: string, over: Partial<IssueSummary>): void {
  server = server.map((row) =>
    row.key === key ? { ...row, ...over, last_seq: row.last_seq + 1 } : row
  );
}

const issueEvent = (
  key: string,
  changed: readonly string[],
  { ancestors = [], type = "issue.updated" }: { ancestors?: string[]; type?: string } = {}
) =>
  ({
    actor: { id: "bob", kind: "user" },
    id: 1,
    issue_key: key,
    notify: false,
    payload: { ancestors, changed, key },
    project: "CORE",
    seq: 1,
    type,
  }) as unknown as DispatchEvent;

function tell(client: DispatchQueryClient, ...events: readonly DispatchEvent[]): void {
  const targets = events.flatMap((event) => eventRefreshTargets(event, "alice"));
  refreshQueries(client, [], targets);
}

function later(ms: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, ms);
  return promise;
}

async function answerLater(address: string, ms: number, signal: AbortSignal | undefined) {
  const url = new URL(address, "http://dispatch.test");
  const asked = Number(url.searchParams.get("limit"));
  url.searchParams.set("limit", String(Math.min(asked, pageCap)));
  const answer = issueListAnswer(server, url);
  const failed = failing(url.searchParams.getAll("key"));
  await later(ms);
  signal?.throwIfAborted();
  if (failed) throw new Error("no answer");
  return answer;
}

function freshList(filters: IssueFilters): IssueSummary[] {
  const rows: IssueSummary[] = [];
  let address: string | null = routeUrl("/api/v2/issues", {}, { ...filters, limit: 250 });
  while (address !== null) {
    const page = issueListAnswer(server, address);
    rows.push(...page.items);
    address = page.next;
  }
  return rows.sort(inIssueListOrder);
}

async function settle(): Promise<void> {
  for (let turn = 0; turn < 40; turn += 1) await Promise.resolve();
}

async function advance(ms: number, step = 10): Promise<void> {
  for (let elapsed = 0; elapsed < ms; elapsed += step) {
    jest.advanceTimersByTime(Math.min(step, ms - elapsed));
    await settle();
  }
}

function pageClient(): DispatchQueryClient {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  trackQueryFetches(client);
  stops.push(() => client.clear());
  return client;
}

function show(
  client: DispatchQueryClient,
  query: QueryObserverOptions<
    IssueSummary[],
    Error,
    IssueSummary[],
    IssueSummary[],
    unknown[]
  > = projectIssuesQuery("CORE", [])
): () => void {
  const observer = new QueryObserver(client, { ...query, staleTime: Number.POSITIVE_INFINITY });
  const stop = observer.subscribe(() => undefined);
  stops.push(stop);
  return stop;
}

const projectKey = projectIssuesQuery("CORE", []).queryKey;
const shown = (client: DispatchQueryClient, queryKey: QueryKey = projectKey) =>
  client.getQueryData<IssueSummary[]>(queryKey) ?? [];
const titleOf = (client: DispatchQueryClient, key: string) =>
  shown(client).find((row) => row.key === key)?.title;

beforeEach(() => {
  jest.useFakeTimers();
  server = [];
  wholeMs = 20;
  namedMs = 20;
  pageCap = 250;
  failing = () => false;
  wholes = [];
  named = [];
  stops.push(
    ...[
      spyOn(api, "listIssues").mockImplementation(async (filters = {}, { signal } = {}) => {
        wholes.push(Date.now());
        const rows = freshList(filters);
        const failed = failing([]);
        await later(wholeMs);
        signal?.throwIfAborted();
        if (failed) throw new Error("no answer");
        return rows;
      }),
      spyOn(api, "listIssuePage").mockImplementation((query, { signal } = {}) => {
        const whole = query.key === undefined && query.ancestor === undefined;
        if (whole) wholes.push(Date.now());
        else named.push([...(query.key ?? [])]);
        return answerLater(
          routeUrl("/api/v2/issues", {}, query),
          whole ? wholeMs : namedMs,
          signal
        );
      }),
      spyOn(api, "nextIssuePage").mockImplementation((address, { signal } = {}) =>
        answerLater(address, namedMs, signal)
      ),
    ].map((spy) => () => spy.mockRestore())
  );
});

afterEach(() => {
  limitBackgroundReads(undefined);
  for (const stop of stops.splice(0).reverse()) stop();
  jest.useRealTimers();
});

test("60 issues changed at once are read by name with room for all of them", async () => {
  server = rowsTo(70);
  const client = pageClient();
  show(client);
  await advance(1_500);
  const keys = server.slice(0, 60).map(({ key }) => key);
  for (const key of keys) write(key, { title: `New ${key}` });
  tell(client, ...keys.map((key) => issueEvent(key, ["title"])));
  await advance(200);

  expect(wholes).toHaveLength(1);
  expect(named).toEqual([keys]);
  expect(api.listIssuePage).toHaveBeenCalledWith(
    { key: keys, limit: 60, project: ["CORE"], sort: "created" },
    { signal: expect.any(AbortSignal) }
  );
  expect(api.nextIssuePage).not.toHaveBeenCalled();
  expect(shown(client)).toEqual(freshList({ project: ["CORE"] }));
});

test("300 changed issues go in requests of at most 250, each read to its end", async () => {
  server = rowsTo(320);
  const client = pageClient();
  show(client);
  await advance(1_500);
  pageCap = 100;
  const keys = server.slice(0, 300).map(({ key }) => key);
  for (const key of keys) write(key, { title: `New ${key}` });
  tell(client, ...keys.map((key) => issueEvent(key, ["title"])));
  await advance(300);

  expect(named.map(({ length }) => length)).toEqual([250, 50]);
  expect(wholes).toHaveLength(1);
  expect(shown(client)).toEqual(freshList({ project: ["CORE"] }));
});

test("a closed issue leaves the open list only once every request answered, and a failed read is owed in full", async () => {
  server = rowsTo(300);
  const client = pageClient();
  const open = projectIssuesQuery("CORE", [], true);
  show(client, open);
  await advance(1_500);
  const before = shown(client, open.queryKey);
  for (const { key } of before) write(key, { closed_at: "2026-09-10T00:00:00Z", status: "done" });
  failing = (key) => key.includes("CORE-300");
  tell(client, ...before.map(({ key }) => issueEvent(key, ["status"])));
  await advance(300);
  expect(named.map(({ length }) => length)).toEqual([250, 50]);
  expect(shown(client, open.queryKey)).toEqual(before);

  failing = () => false;
  named = [];
  tell(client, issueEvent("CORE-1", ["title"]));
  await advance(1_500);
  expect(named.flat()).toHaveLength(300);
  expect(shown(client, open.queryKey)).toEqual([]);
  expect(wholes).toHaveLength(1);
});

test("a change during a whole read shows before it lands, and is read again after it", async () => {
  server = rowsTo(5);
  const client = pageClient();
  show(client);
  await advance(1_500);
  wholeMs = 5_000;
  void client.invalidateQueries({ queryKey: projectKey });
  await advance(500);
  write("CORE-2", { title: "Renamed" });
  server = [...server, numbered(6)];
  tell(
    client,
    issueEvent("CORE-2", ["title"]),
    issueEvent("CORE-6", [], { type: "issue.created" })
  );
  await advance(100);

  expect(client.isFetching({ queryKey: projectKey })).toBe(1);
  expect(shown(client)).toEqual(freshList({ project: ["CORE"] }));
  expect(named).toEqual([["CORE-2", "CORE-6"]]);

  let wentBack = false;
  stops.push(
    client.getQueryCache().subscribe(() => {
      wentBack ||=
        titleOf(client, "CORE-2") !== "Renamed" || titleOf(client, "CORE-6") === undefined;
    })
  );
  await advance(4_390);
  expect(client.isFetching({ queryKey: projectKey })).toBe(1);
  await advance(100);
  expect(wentBack).toBe(false);
  expect(named).toEqual([
    ["CORE-2", "CORE-6"],
    ["CORE-2", "CORE-6"],
  ]);
  expect(shown(client)).toEqual(freshList({ project: ["CORE"] }));
  expect(wholes).toHaveLength(2);
});

test("a change whose read by name is out when a whole read lands shows beside the whole read that follows", async () => {
  server = rowsTo(3);
  const client = pageClient();
  show(client);
  await advance(1_500);
  wholeMs = 3_000;
  namedMs = 500;
  readingAs(
    backgroundRead(),
    () => void client.refetchQueries({ exact: true, queryKey: projectKey })
  );
  await advance(500);
  refreshQueries(client, [{ queryKey: projectKey }]);
  await advance(2_200);
  write("CORE-1", { title: "Renamed" });
  tell(client, issueEvent("CORE-1", ["title"]));
  await advance(1_500);
  expect(wholes).toHaveLength(3);
  expect(client.isFetching({ exact: true, queryKey: projectKey })).toBe(1);
  expect(titleOf(client, "CORE-1")).toBe("Renamed");
  await advance(3_000);
  expect(shown(client)).toEqual(freshList({ project: ["CORE"] }));
  expect(wholes).toHaveLength(3);
});

function waitingFeed(client: DispatchQueryClient): (event: DispatchEvent) => void {
  const sockets = installFakeLiveSockets();
  client.setQueryData(["whoami"], { event_head: "5", kind: "user", login: "alice" });
  const feed = renderHook(() => useEventFeed(), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  const socket = sockets.latest();
  stops.push(() => {
    feed.unmount();
    liveSocketFor(client).close();
    sockets.restore();
  });
  const connect = () => {
    act(() => socket.open());
    const { resume, sub } = socket.subscribed("events");
    expect(resume).toEqual({ since: "5" });
    act(() => socket.receive({ type: "events_start", sub, since: "5", replay_complete: true }));
  };
  return (event) => {
    if (socket.readyState === 0) connect();
    const { sub } = socket.subscribed("events");
    act(() => socket.receive({ type: "event", sub, id: "6", event: { ...event, id: 6, seq: 6 } }));
  };
}

const oneChange = {
  closes: () => {
    write("CORE-100", closedRow);
    return issueEvent("CORE-100", ["status", "closed_at"]);
  },
  opens: () => {
    server = [...server, numbered(601, { status: "in_progress" })];
    return issueEvent("CORE-601", [], { type: "issue.created" });
  },
};
const oneChangeReads = [
  "the first load",
  "a later read that a person waits for",
  "a later read in the background",
] as const;
const oneChangeCases = (["closes", "opens"] as const).flatMap((change) =>
  oneChangeReads.flatMap((during) =>
    [200, 600, 1_000, 1_150].map((after) => [change, during, after] as const)
  )
);

test.each(oneChangeCases)(
  "one issue that %s during %s is right in the list 1.5 seconds after its event, %i ms in",
  async (change, during, after) => {
    spyOn(api, "listIssues").mockRestore();
    const query = projectIssuesQuery("CORE", [], true);
    server = rowsTo(600).map((row, index) => ({
      ...row,
      status: index < 300 ? "todo" : "in_progress",
    }));
    const client = pageClient();
    const hear = waitingFeed(client);
    wholeMs = 400;
    namedMs = 400;
    show(client, query);
    if (during !== "the first load") {
      await advance(5_000, 50);
      expect(shown(client, query.queryKey)).toHaveLength(600);
      const again = () => void client.refetchQueries({ exact: true, queryKey: query.queryKey });
      if (during === "a later read in the background") readingAs(backgroundRead(), again);
      else again();
    }
    await advance(after);
    expect(client.isFetching({ exact: true, queryKey: query.queryKey })).toBe(1);
    hear(oneChange[change]());
    for (const wait of [1_500, 3_500]) {
      await advance(wait);
      expect(shown(client, query.queryKey)).toEqual(freshList({ open: true, project: ["CORE"] }));
    }
    expect(client.isFetching()).toBe(0);
  }
);

test("an ordinary invalidation during a named read still gets a whole read", async () => {
  server = rowsTo(5);
  const client = pageClient();
  show(client);
  await advance(1_500);
  namedMs = 300;
  tell(client, issueEvent("CORE-2", ["title"]));
  await advance(100);
  write("CORE-4", { title: "Unannounced" });
  void client.invalidateQueries({ queryKey: projectKey });
  await advance(1_500);

  expect(named).toEqual([["CORE-2"]]);
  expect(wholes).toHaveLength(2);
  expect(titleOf(client, "CORE-4")).toBe("Unannounced");
});

test("a window focus during a named read still gets a whole read", async () => {
  limitBackgroundReads({ claim: async (costs) => costs().reduce((sum, cost) => sum + cost, 0) });
  server = rowsTo(5);
  const client = pageClient();
  show(client);
  await advance(1_500);
  namedMs = 300;
  tell(client, issueEvent("CORE-2", ["title"]));
  await advance(100);
  expect(named).toEqual([["CORE-2"]]);
  write("CORE-4", { title: "Unannounced" });
  client.getQueryCache().onFocus();
  await advance(1_500);

  expect(wholes).toHaveLength(2);
  expect(titleOf(client, "CORE-4")).toBe("Unannounced");
});

test("a list that nothing shows is read whole when it is shown again", async () => {
  server = rowsTo(5);
  const client = pageClient();
  const hide = show(client);
  await advance(1_500);
  hide();
  write("CORE-2", { title: "Renamed" });
  tell(client, issueEvent("CORE-2", ["title"]));
  await advance(1_500);
  expect([wholes.length, named.length]).toEqual([1, 0]);

  show(client);
  await advance(200);
  expect([wholes.length, named.length]).toEqual([2, 0]);
  expect(titleOf(client, "CORE-2")).toBe("Renamed");
});

test("changes told within a second of a named read go together in the next one", async () => {
  server = rowsTo(5);
  const client = pageClient();
  show(client);
  await advance(1_500);
  tell(client, issueEvent("CORE-1", ["title"], { ancestors: ["CORE-5"] }));
  await advance(100);
  tell(client, issueEvent("CORE-2", ["title"]));
  await advance(300);
  tell(client, issueEvent("CORE-3", ["status"], { ancestors: ["CORE-4"] }));
  await advance(1_000);

  expect(named).toEqual([
    ["CORE-1", "CORE-5"],
    ["CORE-2", "CORE-3", "CORE-4"],
  ]);
});

const family = (children: number | null, parent: string | null): Partial<IssueSummary> => ({
  parent,
  progress: { children: children === null ? null : { done: 0, total: children }, tasks: null },
});

test("issues that inherit a priority enter and leave its list with the issue above them", async () => {
  server = [
    numbered(1, family(1, null)),
    numbered(2, family(1, "CORE-1")),
    numbered(3, family(null, "CORE-2")),
    numbered(4, { ...family(null, null), advances: [{ id: PRIORITY, inherited: false }] }),
  ];
  const client = pageClient();
  const list = advancesIssuesQuery({ advances: PRIORITY });
  const keys = () => shown(client, list.queryKey).map(({ key }) => key);
  show(client, list);
  await advance(1_500);
  expect(keys()).toEqual(["CORE-4"]);

  for (const key of ["CORE-1", "CORE-2", "CORE-3"]) {
    write(key, { advances: [{ id: PRIORITY, inherited: key !== "CORE-1" }] });
  }
  tell(client, issueEvent("CORE-1", ["advances"]));
  await advance(300);
  expect(keys()).toEqual(["CORE-1", "CORE-2", "CORE-3", "CORE-4"]);

  for (const key of ["CORE-1", "CORE-2", "CORE-3"]) write(key, { advances: [] });
  tell(client, issueEvent("CORE-1", ["advances"]));
  await advance(1_500);
  expect(keys()).toEqual(["CORE-4"]);
  expect(wholes).toHaveLength(1);
});

test("a project list reads the issues below one whose inherited fields changed", async () => {
  server = [
    numbered(1, family(1, null)),
    numbered(2, family(1, "CORE-1")),
    numbered(3, family(null, "CORE-2")),
    numbered(4),
  ];
  const client = pageClient();
  show(client);
  await advance(1_500);
  for (const key of ["CORE-1", "CORE-2", "CORE-3"]) {
    write(key, { advances: [{ id: PRIORITY, inherited: key !== "CORE-1" }] });
  }
  tell(client, issueEvent("CORE-1", ["advances"]));
  await advance(300);

  expect(named).toEqual([["CORE-1"], []]);
  expect(api.listIssuePage).toHaveBeenLastCalledWith(
    { ancestor: "CORE-1", limit: 250, project: ["CORE"], sort: "created" },
    { signal: expect.any(AbortSignal) }
  );
  expect(shown(client)).toEqual(freshList({ project: ["CORE"] }));
});

const RUNNING = ["in_progress", "testing", "needs_review", "retro"] as const;

test.each([
  {
    between: { status: "todo" } as const,
    filters: { advances: ["none"], status: [...RUNNING] } satisfies IssueFilters,
    name: "no priority's list",
    query: advancesIssuesQuery({ advances: "none", statuses: RUNNING }),
  },
  {
    between: { closed_at: "2026-09-10T00:00:00Z", status: "done" } as const,
    filters: { open: true, project: ["CORE"] } satisfies IssueFilters,
    name: "a project's open list",
    query: projectIssuesQuery("CORE", [], true),
  },
])("$name follows an issue whose parent it does not hold", async ({ between, filters, query }) => {
  server = [
    numbered(1, { ...family(1, null), status: "in_progress" }),
    numbered(2, { ...family(1, "CORE-1"), ...between }),
    numbered(3, { ...family(null, "CORE-2"), status: "in_progress" }),
  ];
  const client = pageClient();
  show(client, query);
  await advance(1_500);
  expect(shown(client, query.queryKey).map(({ key }) => key)).toEqual(["CORE-1", "CORE-3"]);

  for (const key of ["CORE-1", "CORE-2", "CORE-3"]) {
    write(key, { advances: [{ id: PRIORITY, inherited: key !== "CORE-1" }] });
  }
  tell(client, issueEvent("CORE-1", ["advances"]));
  await advance(1_500);
  expect(shown(client, query.queryKey)).toEqual(freshList(filters));
  expect(wholes).toHaveLength(1);
});

test("sixty issues without children that take a priority at once cost a list two requests", async () => {
  server = rowsTo(60).map((row) => ({ ...row, ...family(null, null), status: "in_progress" }));
  const client = pageClient();
  const list = advancesIssuesQuery({ advances: "none", statuses: RUNNING });
  show(client, list);
  await advance(1_500);
  for (const { key } of server) write(key, { advances: [{ id: PRIORITY, inherited: false }] });
  tell(client, ...server.map(({ key }) => issueEvent(key, ["advances"])));
  await advance(1_500);
  expect(named).toHaveLength(2);
  expect(shown(client, list.queryKey)).toEqual([]);
});

test("a priority's list shows a new title, claim, assignee or label beside another change", async () => {
  const advances = [{ id: PRIORITY, inherited: false }];
  server = rowsTo(3).map((row) => ({ ...row, advances }));
  const client = pageClient();
  const list = advancesIssuesQuery({ advances: PRIORITY });
  show(client, list);
  await advance(1_500);
  const claim = { actor: { id: "bob", kind: "user" }, at: "2026-09-10T00:00:00Z" } as const;
  for (const change of [
    { title: "Renamed" },
    { claim },
    { assignee: "bob" },
    { labels: ["legion"] },
  ]) {
    write("CORE-1", change);
    write("CORE-2", { rank: `U0000${Object.keys(change)[0]}` });
    tell(client, issueEvent("CORE-1", Object.keys(change)), issueEvent("CORE-2", ["rank"]));
    await advance(1_500);
    expect(shown(client, list.queryKey)).toEqual(freshList({ advances: [PRIORITY] }));
  }
  expect(wholes).toHaveLength(1);
});

test.each([
  {
    list: advancesIssuesQuery({ advances: PRIORITY }, true),
    name: "a priority's list",
    outside: { advances: [] },
  },
  {
    list: documentIssueQuery({
      labels: [],
      priorities: [],
      projects: ["CORE"],
      statuses: ["todo"],
    }),
    name: "a document's table",
    outside: { status: "icebox" },
  },
] satisfies {
  list: { queryKey: QueryKey };
  name: string;
  outside: Partial<IssueSummary>;
}[])(
  "$name shows a new title, claim and assignee of its issues while its whole read is out, and that of an issue the read brings in after it",
  async ({ list, outside }) => {
    const inside: Pick<IssueSummary, "advances" | "status"> = {
      advances: [{ id: PRIORITY, inherited: false }],
      status: "todo",
    };
    server = rowsTo(600).map((row) => ({
      ...row,
      ...inside,
      ...(row.key === "CORE-5" ? outside : {}),
    }));
    const client = pageClient();
    const { queryKey } = list;
    const held = (key: string) => shown(client, queryKey).find((row) => row.key === key);
    show(client, list as Parameters<typeof show>[1]);
    await advance(1_500);
    wholes = [];
    named = [];
    wholeMs = 8_000;
    write("CORE-5", inside);
    readingAs(backgroundRead(), () => void client.refetchQueries({ exact: true, queryKey }));
    await advance(500);
    write("CORE-1", { title: "Renamed" });
    write("CORE-2", { claim: { actor: { id: "bob", kind: "user" }, at: "2026-09-10T00:00:00Z" } });
    write("CORE-3", { assignee: "bob" });
    write("CORE-5", { title: "Brought in" });
    tell(
      client,
      issueEvent("CORE-1", ["title"]),
      issueEvent("CORE-2", ["claim"]),
      issueEvent("CORE-3", ["assignee"]),
      issueEvent("CORE-5", ["title"])
    );
    await advance(1_500);
    expect(client.isFetching({ exact: true, queryKey })).toBe(1);
    expect(held("CORE-1")?.title).toBe("Renamed");
    expect(held("CORE-2")?.claim?.actor.id).toBe("bob");
    expect(held("CORE-3")?.assignee).toBe("bob");
    expect(named).toEqual([["CORE-1", "CORE-2", "CORE-3"]]);
    let wentBack = false;
    stops.push(
      client.getQueryCache().subscribe(() => {
        wentBack ||= held("CORE-1")?.title !== "Renamed";
      })
    );
    await advance(9_000, 50);
    expect(wentBack).toBe(false);
    expect(held("CORE-5")?.title).toBe("Brought in");
    expect(shown(client, queryKey)).toHaveLength(600);
    expect(wholes).toHaveLength(1);
  }
);

const ownChecks = [
  { list: advancesIssuesQuery({ advances: PRIORITY }), name: "a priority's list" },
  {
    list: documentIssueQuery({ labels: [], priorities: [], projects: ["CORE"], statuses: [] }),
    name: "a document's table",
  },
].flatMap((shownList) =>
  (["no read", "a read by name", "a whole read"] as const).flatMap((out) =>
    (["outright", "by a check"] as const).map((owed) => ({ ...shownList, out, owed }))
  )
);

test.each(ownChecks)(
  "$name shows a new title beside the whole read that the same refresh owes it $owed, with $out out",
  async ({ list, out, owed }) => {
    server = rowsTo(3).map((row) => ({ ...row, advances: inPriority }));
    const client = pageClient();
    const { queryKey } = list;
    show(client, list as Parameters<typeof show>[1]);
    await advance(1_500);
    wholeMs = 3_000;
    namedMs = 400;
    if (out === "a read by name") tell(client, issueEvent("CORE-2", ["title"]));
    if (out === "a whole read")
      readingAs(backgroundRead(), () => void client.refetchQueries({ exact: true, queryKey }));
    await advance(200);
    write("CORE-1", { title: "Renamed" });
    const title = eventRefreshTargets(issueEvent("CORE-1", ["title"]), "alice");
    refreshQueries(
      client,
      [],
      [{ queryKey, ...(owed === "outright" ? {} : { when: () => true }) }, ...title]
    );
    await advance(1_500);
    expect(client.isFetching({ exact: true, queryKey })).toBe(1);
    expect(shown(client, queryKey)[0]?.title).toBe("Renamed");
    await advance(8_000);
    expect(shown(client, queryKey)).toEqual(server);
    expect(client.isFetching()).toBe(0);
  }
);

test("a read by name that fails beside a whole read is tried again a second later", async () => {
  server = rowsTo(3);
  const client = pageClient();
  show(client);
  await advance(1_500);
  wholeMs = 5_000;
  readingAs(
    backgroundRead(),
    () => void client.refetchQueries({ exact: true, queryKey: projectKey })
  );
  await advance(500);
  failing = (key) => key.length > 0;
  write("CORE-1", { title: "Renamed" });
  tell(client, issueEvent("CORE-1", ["title"]));
  await advance(500);
  expect(titleOf(client, "CORE-1")).toBe("Issue 1");
  failing = () => false;
  await advance(1_000);
  expect(client.isFetching({ exact: true, queryKey: projectKey })).toBe(1);
  expect(titleOf(client, "CORE-1")).toBe("Renamed");
  expect(named).toEqual([["CORE-1"], ["CORE-1"]]);
});

test.each([
  {
    end: (client: DispatchQueryClient) =>
      refreshQueries(client, [{ discardData: true, queryKey: projectKey }]),
    name: "a list that a change of access dropped",
  },
  {
    end: (client: DispatchQueryClient) => {
      client.clear();
      show(client);
    },
    name: "the list of the next login",
  },
])("$name asks for no row by name that was being read or waited before", async ({ end }) => {
  server = rowsTo(3);
  const client = pageClient();
  show(client);
  await advance(1_500);
  wholeMs = 3_000;
  namedMs = 500;
  readingAs(
    backgroundRead(),
    () => void client.refetchQueries({ exact: true, queryKey: projectKey })
  );
  await advance(500);
  tell(client, issueEvent("CORE-1", ["title"]));
  await advance(100);
  tell(client, issueEvent("CORE-2", ["title"]));
  await advance(100);
  expect(named).toEqual([["CORE-1"]]);
  end(client);
  await advance(600);
  refreshQueries(client, [{ queryKey: projectKey }]);
  await advance(8_000);
  expect(shown(client)).toHaveLength(3);
  expect(named).toEqual([["CORE-1"]]);
});

test.each(ownChecks.filter(({ out, owed }) => out === "no read" && owed === "outright"))(
  "$name shows a new title beside the next whole read when its first read was out at the event and a whole read is owed too",
  async ({ list }) => {
    server = rowsTo(3).map((row) => ({ ...row, advances: inPriority }));
    const client = pageClient();
    const { queryKey } = list;
    wholeMs = 3_000;
    show(client, list as Parameters<typeof show>[1]);
    await advance(500);
    write("CORE-1", { title: "Renamed" });
    refreshQueries(
      client,
      [],
      [{ queryKey }, ...eventRefreshTargets(issueEvent("CORE-1", ["title"]), "alice")]
    );
    await advance(4_000);
    expect(client.isFetching({ exact: true, queryKey })).toBe(1);
    expect(shown(client, queryKey)[0]?.title).toBe("Renamed");
    await advance(8_000);
    expect(shown(client, queryKey)).toEqual(server);
  }
);

test("a priority's list loses no new title that comes while another is read by name", async () => {
  server = rowsTo(3).map((row) => ({ ...row, advances: inPriority }));
  const client = pageClient();
  const list = advancesIssuesQuery({ advances: PRIORITY });
  show(client, list);
  await advance(1_500);
  namedMs = 1_000;
  write("CORE-1", { title: "First" });
  tell(client, issueEvent("CORE-1", ["title"]));
  await advance(500);
  write("CORE-1", { title: "Second" });
  write("CORE-2", { title: "Other" });
  tell(client, issueEvent("CORE-1", ["title"]), issueEvent("CORE-2", ["title"]));
  await advance(3_000);
  expect(shown(client, list.queryKey).map(({ title }) => title)).toEqual([
    "Second",
    "Other",
    "Issue 3",
  ]);
  expect(wholes).toHaveLength(1);
});

test.each(["access_group.changed", "project.access_changed"] as const)(
  "a priority's list takes the issues of a project that the reader gets with %s, and drops those of a lost one",
  async (type) => {
    const advances = [{ id: PRIORITY, inherited: false }];
    const held = numbered(1, { advances });
    const lost = numbered(2, { advances, key: "LOST-2" });
    const got = numbered(3, { advances, key: "GOT-3" });
    server = [held, lost];
    const client = pageClient();
    const list = advancesIssuesQuery({ advances: PRIORITY });
    show(client, list);
    await advance(1_500);
    expect(shown(client, list.queryKey)).toEqual([held, lost]);
    server = [held, got];
    tell(client, { ...issueEvent("", []), issue_key: null, payload: {}, type } as DispatchEvent);
    expect(shown(client, list.queryKey)).toEqual([]);
    await advance(1_500);
    expect(shown(client, list.queryKey)).toEqual([held, got]);
  }
);

test("a failed read of named rows is made good by the next whole read, with no event after it", async () => {
  server = rowsTo(3);
  const client = pageClient();
  show(client);
  await advance(1_500);
  write("CORE-1", { title: "Renamed" });
  failing = () => true;
  tell(client, issueEvent("CORE-1", ["title"]));
  await advance(1_500);
  expect(titleOf(client, "CORE-1")).toBe("Issue 1");
  failing = () => false;
  await advance(WHOLE_REREAD_INTERVAL_MS, 100);
  expect(titleOf(client, "CORE-1")).toBe("Renamed");
  expect(wholes).toHaveLength(2);
});

test("a whole read that failed is made good by the next one, at most once a minute, with no event after it", async () => {
  server = rowsTo(3);
  const client = pageClient();
  show(client);
  await advance(1_500);
  write("CORE-1", { title: "Renamed" });
  failing = () => true;
  readingAs(backgroundRead(), () => void client.refetchQueries());
  await advance(3 * WHOLE_REREAD_INTERVAL_MS + 1_000, 100);
  expect(titleOf(client, "CORE-1")).toBe("Issue 1");
  expect(wholes).toHaveLength(5);
  failing = () => false;
  await advance(WHOLE_REREAD_INTERVAL_MS, 100);
  expect(titleOf(client, "CORE-1")).toBe("Renamed");
  await advance(5 * WHOLE_REREAD_INTERVAL_MS, 100);
  expect(wholes).toHaveLength(6);
});

test("a first read of a list that failed is not read again by itself", async () => {
  server = rowsTo(3);
  failing = () => true;
  const client = pageClient();
  show(client);
  await advance(1_500);
  expect(client.getQueryState(projectIssuesQuery("CORE", []).queryKey)?.status).toBe("error");
  await advance(5 * WHOLE_REREAD_INTERVAL_MS, 100);
  expect(wholes).toHaveLength(1);
});

test("a whole read that fails on one batch of doubted rows calls off the other batches", async () => {
  server = rowsTo(600);
  const client = pageClient();
  show(client, projectIssuesQuery("CORE", [], true));
  await advance(1_500);
  server = server.slice(300);
  failing = (key) => key.length === 50;
  const pages = spyOn(api, "listIssuePage");
  pages.mockClear();
  readingAs(backgroundRead(), () => void client.refetchQueries());
  await advance(1_000);
  const byKey = pages.mock.calls.filter(([{ key }]) => key !== undefined);
  expect(byKey.map(([{ key }]) => key?.length)).toEqual([250, 50]);
  expect(byKey.map(([, options]) => options?.signal?.aborted)).toEqual([true, true]);
});

test("while an issue opens or closes each second, the next whole read repairs all that no event named", async () => {
  server = rowsTo(600).map((row) => (row.key === "CORE-3" ? { ...row, ...closedRow } : row));
  wholeMs = 400;
  namedMs = 400;
  const client = pageClient();
  const list = projectIssuesQuery("CORE", [], true);
  const held = () => new Map(shown(client, list.queryKey).map((row) => [row.key, row.title]));
  show(client, list);
  await advance(5_000, 50);
  wholes = [];
  const pages = spyOn(api, "nextIssuePage");
  pages.mockClear();
  write("CORE-1", { title: "Renamed" });
  write("CORE-2", closedRow);
  write("CORE-3", { closed_at: null, status: "todo" });
  for (let second = 0; second < 70; second += 1) {
    if (second % 2 === 0) {
      write(`CORE-${second + 100}`, closedRow);
      tell(client, issueEvent(`CORE-${second + 100}`, ["status", "closed_at"]));
    } else {
      server = [...server, numbered(second + 601)];
      tell(client, issueEvent(`CORE-${second + 601}`, [], { type: "issue.created" }));
    }
    await advance(1_000, 50);
    if (second === 50) {
      expect(wholes).toHaveLength(0);
      expect([held().get("CORE-1"), held().has("CORE-2"), held().has("CORE-3")]).toEqual([
        "Issue 1",
        true,
        false,
      ]);
    }
  }
  expect(wholes).toHaveLength(1);
  expect(pages).toHaveBeenCalledTimes(2);
  expect([held().get("CORE-1"), held().has("CORE-2"), held().has("CORE-3")]).toEqual([
    "Renamed",
    false,
    true,
  ]);
  await advance(3_000, 50);
  expect(shown(client, list.queryKey)).toEqual(freshList({ open: true, project: ["CORE"] }));
  expect(wholes).toHaveLength(1);
});

test("an issue that its event took out of the list does not come back with a whole read that had read it before", async () => {
  server = rowsTo(600);
  wholeMs = 400;
  namedMs = 400;
  const client = pageClient();
  const list = projectIssuesQuery("CORE", [], true);
  show(client, list);
  await advance(5_000, 50);
  readingAs(
    backgroundRead(),
    () => void client.refetchQueries({ exact: true, queryKey: list.queryKey })
  );
  await advance(450);
  write("CORE-1", closedRow);
  tell(client, issueEvent("CORE-1", ["status", "closed_at"]));
  await advance(450);
  const isShown = () => shown(client, list.queryKey).some(({ key }) => key === "CORE-1");
  expect(client.isFetching({ exact: true, queryKey: list.queryKey })).toBe(1);
  expect(isShown()).toBe(false);
  let cameBack = false;
  stops.push(
    client.getQueryCache().subscribe(() => {
      cameBack ||= isShown();
    })
  );
  await advance(5_000, 50);
  expect(client.isFetching()).toBe(0);
  expect(cameBack).toBe(false);
});

test("a whole read that brings a newer row than the read by name beside it keeps the newer row", async () => {
  server = rowsTo(600);
  wholeMs = 400;
  namedMs = 400;
  const client = pageClient();
  show(client);
  await advance(5_000, 50);
  readingAs(
    backgroundRead(),
    () => void client.refetchQueries({ exact: true, queryKey: projectKey })
  );
  await advance(100);
  write("CORE-600", { title: "First" });
  tell(client, issueEvent("CORE-600", ["title"]));
  await advance(600);
  write("CORE-600", { title: "Second" });
  await advance(450);
  expect(titleOf(client, "CORE-600")).toBe("First");
  expect(named).toEqual([["CORE-600"]]);
  await advance(200);
  expect(titleOf(client, "CORE-600")).toBe("Second");
});

test("one change a second for two minutes shows each within 1.5 seconds and reads the whole list once a minute", async () => {
  server = rowsTo(30);
  const client = pageClient();
  show(client);
  await advance(1_500);
  wholeMs = 3_000;
  const waiting = new Map<number, number>();
  const delays: number[] = [];
  stops.push(
    client.getQueryCache().subscribe(() => {
      const held = new Map(shown(client).map((row) => [row.key, row.last_seq]));
      for (const [change, at] of waiting) {
        const row = server[change % 30];
        if (row === undefined || held.get(row.key) !== row.last_seq) continue;
        waiting.delete(change);
        delays.push(Date.now() - at);
      }
    })
  );
  const changes: readonly Partial<IssueSummary>[] = [
    { title: "Renamed" },
    { rank: "T" },
    { status: "testing" },
    { parent: "CORE-30" },
    { resolved_priority: 0 },
    { closed_at: "2026-09-10T00:00:00Z", status: "done" },
  ];
  for (let change = 0; change < 124; change += 1) {
    const key = `CORE-${(change % 30) + 1}`;
    const fields = changes[change % changes.length] ?? {};
    write(key, { ...fields, updated_at: new Date(Date.now()).toISOString() });
    waiting.set(change, Date.now());
    tell(
      client,
      issueEvent(key, Object.keys(fields), {
        ancestors: "parent" in fields ? ["CORE-30"] : [],
      })
    );
    await advance(1_000, 125);
  }
  expect(wholes).toHaveLength(3);
  for (const [index, at] of wholes.slice(1).entries()) {
    expect(at - (wholes[index] ?? 0)).toBeGreaterThanOrEqual(WHOLE_REREAD_INTERVAL_MS);
  }
  await advance(3_000, 125);

  expect(wholes).toHaveLength(3);
  expect(shown(client)).toEqual(freshList({ project: ["CORE"] }));
  expect(waiting.size).toBe(0);
  expect(delays).toHaveLength(124);
  expect(Math.max(...delays)).toBeLessThanOrEqual(1_500);
});

test("a deleted priority reaches every cached shape of issue rows that names it", () => {
  const client = pageClient();
  const row = numbered(1, { advances: [{ id: PRIORITY, inherited: false }] });
  const other = numbered(2);
  const shapes = (held: IssueSummary) => [
    [held],
    { items: [held] },
    { pages: [{ items: [held] }] },
    { pages: [{ issues: [held] }] },
  ];
  const keys = (name: string) => shapes(row).map((_, index) => ["issues", name, index]);
  for (const [index, data] of shapes(row).entries()) {
    client.setQueryData(["issues", "named", index], data);
  }
  for (const [index, data] of shapes(other).entries()) {
    client.setQueryData(["issues", "other", index], data);
  }
  const deleted = {
    actor: { id: "bob", kind: "user" },
    id: 1,
    issue_key: null,
    notify: false,
    payload: { change: "deleted", id: PRIORITY },
    seq: 1,
    type: "priority.updated",
  } as unknown as DispatchEvent;
  tell(client, deleted);

  const stale = (queryKey: QueryKey) => client.getQueryState(queryKey)?.isInvalidated;
  expect(keys("named").map(stale)).toEqual([true, true, true, true]);
  expect(keys("other").map(stale)).toEqual([false, false, false, false]);
});

test("the pages of one background walk ask the budget for one start at a time", async () => {
  const grants: (() => void)[] = [];
  limitBackgroundReads({
    claim: () => {
      const { promise, resolve } = Promise.withResolvers<number>();
      grants.push(() => resolve(1));
      return promise;
    },
  });
  const walk = backgroundRead();
  const pages = [claimAhead(walk), claimAhead(walk), claimAhead(walk)];
  for (const asked of [1, 2, 3]) {
    await settle();
    expect(grants).toHaveLength(asked);
    grants.at(-1)?.();
  }
  await Promise.all(pages);
  expect(walk.claimedAt).toHaveLength(3);
});

test("a background list that is cancelled asks the budget for no start of the pages it gave up", async () => {
  const asked: ReturnType<typeof Promise.withResolvers<number>>[] = [];
  limitBackgroundReads({
    claim: (_costs, signal) => {
      if (signal?.aborted === true) return Promise.reject(signal.reason);
      const start = Promise.withResolvers<number>();
      asked.push(start);
      signal?.addEventListener("abort", () => start.reject(signal.reason));
      return start.promise;
    },
  });
  server = rowsTo(600);
  const cancelled = new AbortController();
  const list = readingAs(backgroundRead(), () =>
    everyIssue(
      {
        first: (query, signal) => api.listIssuePage(query, { signal }),
        next: (address, signal) => api.nextIssuePage(address, { signal }),
      },
      { open: true },
      { signal: cancelled.signal }
    )
  );
  const ended = list.then(String, String);
  await settle();
  asked[0]?.resolve(1);
  await advance(100);
  expect(asked).toHaveLength(2);
  cancelled.abort(new Error("left the page"));
  expect(await ended).toBe("Error: left the page");
  for (let turn = 0; turn < 10; turn += 1) {
    for (const start of asked) start.resolve(1);
    await settle();
  }
  expect(asked).toHaveLength(2);
});

const inPriority = [{ id: PRIORITY, inherited: false }];
const twoStatuses = ["todo", "in_progress"] as const;
const readInPages = [
  {
    advances: [],
    filters: { open: true, project: ["CORE"] },
    name: "a project's open list",
    query: projectIssuesQuery("CORE", [], true),
  },
  {
    advances: [],
    filters: { project: ["CORE"] },
    name: "a project's whole list",
    query: projectIssuesQuery("CORE", []),
  },
  {
    advances: inPriority,
    filters: { advances: [PRIORITY], open: true },
    name: "a priority's open list",
    query: advancesIssuesQuery({ advances: PRIORITY }, true),
  },
  {
    advances: [],
    filters: { advances: ["none"], status: [...twoStatuses] },
    name: "no priority's list",
    query: advancesIssuesQuery({ advances: "none", statuses: twoStatuses }),
  },
  {
    advances: [],
    filters: { project: ["CORE"], status: [...twoStatuses] },
    name: "a document's table",
    query: documentIssueQuery({
      labels: [],
      priorities: [],
      projects: ["CORE"],
      statuses: [...twoStatuses],
    }),
  },
].flatMap((list) =>
  (["first read", "read again"] as const).flatMap((phase) =>
    (["during", "after"] as const).map((told) => ({ ...list, phase, told }))
  )
);

test.each(readInPages)(
  "$name, $phase: two changes that leave the count alone are repaired by their events $told the read",
  async ({ advances, filters, phase, query, told }) => {
    server = rowsTo(600).map((row, at) => ({
      ...row,
      advances,
      status: at < 300 ? "todo" : "in_progress",
    }));
    let hold: Promise<void> | undefined;
    const page = async (address: string, signal: AbortSignal | undefined) => {
      const { searchParams } = new URL(address, "http://dispatch.test");
      const todo = !searchParams.has("key") && searchParams.getAll("status").join() === "todo";
      if (todo) await hold;
      return answerLater(address, 10, signal);
    };
    spyOn(api, "listIssuePage").mockImplementation((asked, { signal } = {}) =>
      page(routeUrl("/api/v2/issues", {}, asked), signal)
    );
    spyOn(api, "nextIssuePage").mockImplementation((address, { signal } = {}) =>
      page(address, signal)
    );
    spyOn(api, "listIssues").mockImplementation((asked = {}, { signal } = {}) =>
      everyIssue(
        {
          first: (first, ends) => api.listIssuePage(first, { signal: ends }),
          next: (address, ends) => api.nextIssuePage(address, { signal: ends }),
        },
        asked,
        { signal }
      )
    );
    const client = pageClient();
    const queryKey: QueryKey = query.queryKey;
    const gate = Promise.withResolvers<void>();
    if (phase === "first read") hold = gate.promise;
    show(client, query as Parameters<typeof show>[1]);
    if (phase === "read again") {
      await advance(1_500);
      hold = gate.promise;
      void client.invalidateQueries({ queryKey });
    }
    await advance(500);
    write("CORE-300", { status: "in_progress" });
    const events = [issueEvent("CORE-300", ["status"])];
    if (filters.open === true || filters.status !== undefined) {
      write("CORE-301", closedRow);
      events.push(issueEvent("CORE-301", ["status", "closed_at"], { type: "issue.closed" }));
    } else {
      server = [...server, numbered(601)];
      events.push(issueEvent("CORE-601", [], { type: "issue.created" }));
    }
    if (told === "during") tell(client, ...events);
    await advance(300);
    gate.resolve();
    await advance(1_500);
    if (told === "after") tell(client, ...events);
    await advance(1_500);
    expect(shown(client, queryKey)).toEqual(freshList(filters));
  }
);
