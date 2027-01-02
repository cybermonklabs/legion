import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import type { DispatchEvent, IssueSummary } from "@legion/contracts";
import { type QueryKey, QueryObserver, type QueryObserverOptions } from "@tanstack/react-query";

import { issueListAnswer } from "../__tests__/issue-list-answers";
import { issueSummary } from "../__tests__/issue-picks";
import { inIssueListOrder } from "../lib/issue-order";
import { api } from "./client";
import { eventRefreshTargets } from "./event-refresh";
import type { IssueFilters } from "./issue-pages";
import { routeUrl } from "./paths";
import { advancesIssuesQuery, projectIssuesQuery } from "./queries";
import { DispatchQueryClient } from "./query-client";
import { refreshQueries, trackQueryFetches, WHOLE_REREAD_INTERVAL_MS } from "./query-refresh";
import { backgroundRead, claimAhead, limitBackgroundReads } from "./read-purpose";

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
        await later(wholeMs);
        signal?.throwIfAborted();
        return rows;
      }),
      spyOn(api, "listIssuePage").mockImplementation((query, { signal } = {}) => {
        named.push([...(query.key ?? [])]);
        return answerLater(routeUrl("/api/v2/issues", {}, query), namedMs, signal);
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

  expect(named).toEqual([["CORE-1", "CORE-2", "CORE-3"]]);
  expect(shown(client)).toEqual(freshList({ project: ["CORE"] }));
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
    await advance(1_000, 50);
  }
  expect(wholes).toHaveLength(3);
  for (const [index, at] of wholes.slice(1).entries()) {
    expect(at - (wholes[index] ?? 0)).toBeGreaterThanOrEqual(WHOLE_REREAD_INTERVAL_MS);
  }
  await advance(3_000, 50);

  expect(wholes).toHaveLength(3);
  expect(shown(client)).toEqual(freshList({ project: ["CORE"] }));
  expect(waiting.size).toBe(0);
  expect(delays).toHaveLength(124);
  expect(Math.max(...delays)).toBeLessThanOrEqual(1_500);
}, 60_000);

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
