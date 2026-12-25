import { expect, setSystemTime, test } from "bun:test";
import type { Params, StoreReader } from "../../sources/store";
import type { FleetPlacement } from "./runtime";
import { maxTreeDepth } from "./transcript-sql";
import {
  FleetStoreRowError,
  type FleetTranscripts,
  hourEnd,
  hourStart,
  membersPerRead,
  parallelReads,
  readFleetTranscripts,
  readHistoryDay,
  sessionKey,
} from "./transcripts";

const cut = { from: 10_000, to: 20_000, observedAt: 21_000, previous: null };
const readSignal = new AbortController().signal;
const nativePath = "/native/session.jsonl";

function placement(
  id: string,
  host = "box",
  kind: FleetPlacement["kind"] = "box",
  fields: Partial<FleetPlacement> = {}
): FleetPlacement {
  return {
    host,
    id,
    kind,
    registration: "live",
    title: null,
    startedAt: null,
    node: null,
    cpu: null,
    memory: null,
    ...fields,
  };
}

function session(id: string, fields: Record<string, unknown> = {}) {
  return {
    host: "box",
    id,
    path: nativePath,
    format: "omp",
    machine: null,
    title: null,
    parentId: null,
    startedAt: "1000",
    endedAt: "9000",
    batch: 1,
    lines: "3",
    ...fields,
  };
}

function member(id: string, fields: Record<string, unknown> = {}) {
  return {
    host: "box",
    id,
    title: null,
    parentId: null as string | null,
    startedAt: "1000",
    endedAt: "19000",
    ...fields,
  };
}

// A refresh, then history days until nothing is left, as the writer's wait runs them.
async function filled(store: StoreReader, result: FleetTranscripts): Promise<FleetTranscripts> {
  const out = { ...result, prices: [...result.prices], firsts: [...result.firsts] };
  const read = new Set(result.firsts.flatMap(({ members }) => members.map(sessionKey)));
  for (;;) {
    const day = await readHistoryDay(
      store,
      cut,
      result.sessions,
      out.progress,
      read,
      readSignal,
      Number.POSITIVE_INFINITY
    );
    if (!day) return out;
    if (day.prices) out.prices.push(day.prices);
    if (day.firsts) out.firsts.push(day.firsts);
    out.progress = day.progress;
  }
}

// The first record this refresh read for a member: undefined when it was not read, null when the
// store holds none or it has no time.
function firstOf({ firsts }: FleetTranscripts, id: string) {
  const read = firsts.find(({ members }) => members.some((member) => member.id === id));
  if (!read) return undefined;
  return read.rows.find((row) => row.id === id)?.first ?? null;
}

function source(
  rows: (read: string, params: Params) => unknown[],
  statements: string[] = []
): StoreReader {
  return async function* <T>(
    sql: string,
    params: Params,
    decode: (raw: unknown) => T,
    signal: AbortSignal
  ) {
    expect(signal).toBe(readSignal);
    expect(params.observedAt).toBe(cut.observedAt);
    const name = /^-- fleet: (\w+)/.exec(sql)?.[1];
    if (!name) throw new Error("Unrecognized Fleet store statement");
    statements.push(name);
    for (const row of rows(name, params)) yield decode(row);
  };
}

const ids = (params: Params, name: string) =>
  (Array.isArray(params[name]) ? params[name] : []) as readonly unknown[];
const live = (params: Params, id: string) => ids(params, "ids").includes(id);

// Answers the walk from member rows: one level of children by parent id, with their details.
function tree(members: ReturnType<typeof member>[], read: string, params: Params) {
  if (read !== "children") return undefined;
  const parents = ids(params, "parents");
  return members.filter(({ parentId }) => parentId !== null && parents.includes(parentId));
}

test("reads the tree's first events for every member, and records and calls only for live sessions", async () => {
  const files: unknown[] = [];
  const levels: (readonly unknown[])[] = [];
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session"))
      return [session("session", { parentId: "parent" })];
    if (read === "sessions" && live(params, "parent"))
      return [session("parent", { path: "/native/parent.jsonl" })];
    if (read === "children") levels.push(ids(params, "parents"));
    const walked = tree(
      [
        member("parent"),
        member("session", { parentId: "parent" }),
        member("child", { parentId: "session" }),
      ],
      read,
      params
    );
    if (walked) return walked;
    if (read === "firsts")
      return [
        {
          host: "box",
          id: "session",
          firstAt: "3000",
          firstKind: "thinking",
          firstRole: "assistant",
        },
        { host: "box", id: "child", firstAt: "4000", firstKind: "user", firstRole: "user:agent" },
        { host: "box", id: "parent", firstAt: "2000", firstKind: "user", firstRole: "user" },
      ];
    if (read === "events") {
      files.push(...ids(params, "files"));
      return [
        {
          host: "box",
          id: "session",
          activityAt: "15000",
          activityKind: "tool_result",
          untimedActivity: "0",
        },
      ];
    }
    return [];
  });
  const refreshed = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  // A first refresh reads the live session's first record; the history fill reads the others.
  expect(refreshed.firsts.flatMap(({ members }) => members.map(({ id }) => id))).toEqual([
    "session",
  ]);
  const result = await filled(store, refreshed);
  const { sessions } = result;
  expect(sessions.map(({ id }) => id).sort()).toEqual(["child", "parent", "session"]);
  expect(files).toEqual([["box", "session", nativePath]]);
  // The walk starts from the live session and its ancestors, then goes one level at a time.
  expect(levels).toEqual([["session", "parent"], ["child"]]);
  const byId = new Map(sessions.map((row) => [row.id, row]));
  expect(byId.get("session")).toMatchObject({
    parentId: "parent",
    activity: { at: 15000, kind: "tool_result" },
    reads: { records: true, calls: true },
  });
  expect(byId.get("child")?.activity).toBeNull();
  expect(firstOf(result, "session")).toEqual({ at: 3000, kind: "thinking", starter: null });
  expect(firstOf(result, "child")).toEqual({ at: 4000, kind: "user", starter: "agent" });
  expect(firstOf(result, "parent")).toEqual({ at: 2000, kind: "user", starter: null });
  expect(result.progress).toEqual({ pricesFrom: 0, firstsFrom: 0 });
});

test("keeps and prices every recorded member, also one whose session row ended before the window", async () => {
  const priced: unknown[] = [];
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "root")) return [session("root")];
    const walked = tree(
      [
        member("root"),
        member("ended", { parentId: "root", endedAt: "5000" }),
        member("inside", { parentId: "ended" }),
        member("ended-leaf", { parentId: "root", endedAt: "4000" }),
      ],
      read,
      params
    );
    if (walked) return walked;
    if (read === "spend") priced.push(...ids(params, "members"));
    return [];
  });
  const result = await filled(
    store,
    await readFleetTranscripts(store, cut, [placement("root")], readSignal)
  );
  expect(result.sessions.map(({ id }) => id).sort()).toEqual([
    "ended",
    "ended-leaf",
    "inside",
    "root",
  ]);
  expect(priced.map((member) => String(member)).sort()).toEqual([
    "box,ended",
    "box,ended-leaf",
    "box,inside",
    "box,root",
  ]);
});

test("says when a launch tree is deeper than the walk", async () => {
  const chain = (depth: number) =>
    Array.from({ length: depth }, (_, level) =>
      member(`level-${level + 1}`, { parentId: level ? `level-${level}` : "root" })
    );
  const read = async (depth: number) =>
    readFleetTranscripts(
      source((name, params) => {
        if (name === "sessions" && live(params, "root")) return [session("root")];
        return tree(chain(depth), name, params) ?? [];
      }),
      cut,
      [placement("root")],
      readSignal
    );
  const deepest = await read(maxTreeDepth);
  expect(deepest.sessions).toHaveLength(maxTreeDepth + 1);
  expect(deepest.coverage.map(({ source }) => source)).not.toContain("Fleet launch trees");
  const deeper = await read(maxTreeDepth + 1);
  expect(deeper.sessions).toHaveLength(maxTreeDepth + 1);
  expect(deeper.coverage).toContainEqual(
    expect.objectContaining({ source: "Fleet launch trees", host: null, state: "partial" })
  );
});

test("follows a parent on the child's own host when the id has copies on two hosts", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "child"))
      return [session("child", { parentId: "shared" })];
    if (read === "sessions" && live(params, "shared"))
      return [
        session("shared", { host: "other", parentId: "wrong-root" }),
        session("shared", { parentId: "right-root" }),
      ];
    if (read === "sessions" && live(params, "right-root")) return [session("right-root")];
    if (read === "sessions" && live(params, "wrong-root"))
      throw new Error("followed the other host's copy");
    if (read === "children")
      expect(ids(params, "parents")).toEqual(["child", "shared", "right-root"]);
    return [];
  });
  const result = await readFleetTranscripts(store, cut, [placement("child")], readSignal);
  expect(result.sessions.map(({ host, id }) => `${host}/${id}`).sort()).toEqual([
    "box/child",
    "box/right-root",
    "box/shared",
  ]);
});

test("reports each host's newest import start and newest record, and dates coverage by the record", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    if (read === "imports") {
      expect(params.hosts).toEqual(["box"]);
      return [{ host: "box", through: "18000", newestRecord: "9000" }];
    }
    return [];
  });
  const { imports, coverage } = await readFleetTranscripts(
    store,
    cut,
    [placement("session")],
    readSignal
  );
  expect(imports).toEqual([{ host: "box", importStarted: 18_000, newestRecord: 9_000 }]);
  expect(coverage).toContainEqual(
    expect.objectContaining({
      source: "Fleet transcript imports",
      host: "box",
      through: new Date(9_000).toISOString(),
      state: "partial",
    })
  );
});

test("a pod takes the store copy its machine names, or the only copy of its session id, and says when none links", async () => {
  const store = source((read, params) =>
    read === "sessions" && live(params, "named")
      ? [
          session("named", { host: "archive", machine: "pod-a" }),
          session("still-writing", { host: "archive", machine: "pod-a", endedAt: null }),
          session("only-copy", { host: "archive" }),
          session("other-machine", { host: "archive", machine: "pod-b" }),
          session("two-copies", { host: "archive" }),
          session("two-copies", { host: "mirror" }),
        ]
      : []
  );
  const result = await readFleetTranscripts(
    store,
    cut,
    ["named", "still-writing", "only-copy", "other-machine", "two-copies", "no-copy"].map((id) =>
      placement(id, "pod-a", "pod", { startedAt: 5_000 })
    ),
    readSignal
  );
  expect(
    result.sessions.map(({ id, host, placementHost }) => [id, host, placementHost]).sort()
  ).toEqual([
    ["named", "archive", "pod-a"],
    ["only-copy", "archive", "pod-a"],
    ["still-writing", "archive", "pod-a"],
  ]);
  expect(result.unlinked.map(({ id }) => id).sort()).toEqual(["other-machine", "two-copies"]);
});

test("a pod with no registered session is not matched to any copy", async () => {
  const statements: string[] = [];
  const store = source(
    (read) => (read === "sessions" ? [session("pod-a", { host: "archive" })] : []),
    statements
  );
  const result = await readFleetTranscripts(
    store,
    cut,
    [placement("pod-a", "pod-a", "pod", { registration: "none" })],
    readSignal
  );
  expect(result.sessions).toEqual([]);
  expect(statements).not.toContain("sessions");
});

test("keeps the last call's argument shape and returns spend for the members read", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    const walked = tree(
      [member("session"), member("child", { parentId: "session" })],
      read,
      params
    );
    if (walked) return walked;
    if (read === "calls")
      return [
        {
          host: "box",
          id: "session",
          at: "12001",
          tool: "bash",
          firstAt: "10000",
          repeats: "1",
          argumentKind: "object",
          fields: "2",
        },
      ];
    if (read === "spend")
      return [
        { host: "box", id: "session", bucket: "0", usd: 0.35, responses: "2" },
        { host: "box", id: "child", bucket: "0", usd: 0, responses: "1" },
      ];
    return [];
  });
  const refreshed = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(refreshed.prices).toEqual([]);
  const result = await filled(store, refreshed);
  expect(result.sessions.find(({ id }) => id === "session")?.call).toEqual({
    at: 12001,
    tool: "bash",
    firstAt: 10000,
    repeats: 1,
    arguments: { kind: "object", fields: 2 },
  });
  // The history fill reads one day of every member's prices, which here holds the whole window.
  expect(result.prices).toEqual([
    {
      members: null,
      from: 0,
      to: hourEnd(cut.to),
      buckets: [
        { host: "box", id: "session", bucket: 0, usd: 0.35, responses: 2 },
        { host: "box", id: "child", bucket: 0, usd: 0, responses: 1 },
      ],
    },
  ]);
});

test("reads prices and first records again only for live, new and changed members", async () => {
  const reads: [string, unknown][] = [];
  const members = [
    member("session"),
    member("child", { parentId: "session" }),
    member("changed", { parentId: "session" }),
    member("new", { parentId: "session" }),
  ];
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    if (read === "changed") {
      expect(params.since).toBe(15_000);
      return [{ host: "box", id: "changed" }];
    }
    if (read === "spend" || read === "firsts")
      reads.push([read, ids(params, "members").map((pair) => (pair as string[])[1])]);
    return tree(members, read, params) ?? [];
  });
  const stored = {
    members: new Set(["session", "child", "changed"].map((id) => sessionKey({ host: "box", id }))),
    progress: { pricesFrom: 0, firstsFrom: 0 },
    since: 15_000,
  };
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal, {
    stored,
  });
  expect(result.restart).toBe(false);
  expect(reads.sort()).toEqual([
    ["firsts", ["session", "changed", "new"]],
    ["spend", ["session", "changed", "new"]],
  ]);
  expect(
    result.prices.map(({ members, from, to }) => [members?.map(({ id }) => id), from, to])
  ).toEqual([[["session", "changed", "new"], hourStart(cut.from), hourEnd(cut.to)]]);
  expect(result.progress).toEqual(stored.progress);
});

test("more changes than one refresh reads start the stored facts over", async () => {
  const many = Array.from({ length: 15_001 }, (_, i) => member(`m-${i}`, { parentId: "session" }));
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    if (read === "changed") return many.map(({ host, id }) => ({ host, id }));
    return tree([member("session"), ...many], read, params) ?? [];
  });
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal, {
    stored: { members: new Set(), progress: { pricesFrom: 0, firstsFrom: 0 }, since: 15_000 },
  });
  expect(result.restart).toBe(true);
  expect(result.progress).toEqual({ pricesFrom: hourEnd(cut.to), firstsFrom: cut.to });
  expect(result.firsts.flatMap(({ members }) => members.map(({ id }) => id))).toEqual(["session"]);
});

// A store whose reads take time: reads started together see the same clock, and each moves it on
// when it ends.
function timed(
  rows: (read: string, params: Params) => unknown[],
  costs: Record<string, number>
): StoreReader {
  return async function* <T>(sql: string, params: Params, decode: (raw: unknown) => T) {
    const name = /^-- fleet: (\w+)/.exec(sql)?.[1] ?? "";
    await new Promise((resolve) => setImmediate(resolve));
    setSystemTime(new Date(Date.now() + (costs[name] ?? 0)));
    for (const row of rows(name, params)) yield decode(row);
  };
}

test("a history day reads one UTC day, newest first, and the window's first day completes the first records", async () => {
  const day = 86_400_000;
  const days = { from: 2 * day + 1_000, to: 4 * day - 1_000, observedAt: 4 * day, previous: null };
  const members = [
    { host: "box", id: "today", startedAt: 3 * day + 5 },
    { host: "box", id: "yesterday", startedAt: 2 * day + 5 },
    { host: "box", id: "old", startedAt: 5 },
  ];
  const reads: [string, unknown][] = [];
  const store = timed((read, params) => {
    if (read === "spend") reads.push(["spend", [Number(params.from), Number(params.to)]]);
    if (read === "firsts")
      reads.push(["firsts", ids(params, "members").map((pair) => (pair as string[])[1])]);
    return [];
  }, {});
  const first = await readHistoryDay(
    store,
    days,
    members,
    { pricesFrom: days.to, firstsFrom: days.to },
    new Set(),
    readSignal,
    Number.POSITIVE_INFINITY
  );
  expect(first?.progress).toEqual({ pricesFrom: 3 * day, firstsFrom: 3 * day });
  const second = await readHistoryDay(
    store,
    days,
    members,
    first!.progress,
    new Set(),
    readSignal,
    Number.POSITIVE_INFINITY
  );
  expect(second?.progress).toEqual({ pricesFrom: 2 * day, firstsFrom: 0 });
  expect(reads).toEqual([
    ["spend", [3 * day, days.to]],
    ["firsts", ["today"]],
    ["spend", [2 * day, 3 * day]],
    ["firsts", ["yesterday", "old"]],
  ]);
  expect(
    await readHistoryDay(
      store,
      days,
      members,
      second!.progress,
      new Set(),
      readSignal,
      Number.POSITIVE_INFINITY
    )
  ).toBeNull();
});

test("a history day whose reads cannot all start before its deadline is not kept", async () => {
  const start = Date.parse("2026-12-25T00:00:00Z");
  setSystemTime(new Date(start));
  try {
    const members = Array.from({ length: 6 * membersPerRead }, (_, i) => ({
      host: "box",
      id: `old-${i}`,
      startedAt: 1_000,
    }));
    let reads = 0;
    const store = timed(
      (read) => {
        if (read === "spend") reads++;
        return [];
      },
      { spend: 20_000 }
    );
    const day = await readHistoryDay(
      store,
      cut,
      members,
      { pricesFrom: cut.to, firstsFrom: cut.to },
      new Set(),
      readSignal,
      start + 10_000
    );
    // One read for each part that starts at once; none starts after the deadline.
    expect(reads).toBe(parallelReads);
    expect(day).toBeNull();
  } finally {
    setSystemTime();
  }
});

test("a failed price read fails the refresh, so the page keeps its last kept data", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    if (read === "spend") throw new Error("Spend source unavailable");
    return [];
  });
  const stored = {
    members: new Set([sessionKey({ host: "box", id: "session" })]),
    progress: { pricesFrom: 0, firstsFrom: 0 },
    since: 15_000,
  };
  await expect(
    readFleetTranscripts(store, cut, [placement("session")], readSignal, { stored })
  ).rejects.toThrow("Spend source unavailable");
});

test("rejects unsafe store data instead of publishing it under a valid cut", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    if (read === "imports") return [{ host: "box", through: "-1", newestRecord: null }];
    return [];
  });
  const failure = readFleetTranscripts(store, cut, [placement("session")], readSignal);
  await expect(failure).rejects.toBeInstanceOf(FleetStoreRowError);
  await expect(failure).rejects.toMatchObject({ statement: "import" });
});

test("names a starter only from an explicit attribution, and keeps an untimed first record's kind", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "agent"))
      return ["agent", "scheduled", "person", "untimed"].map((id) => session(id));
    if (read === "firsts")
      return [
        { host: "box", id: "agent", firstAt: "3000", firstKind: "user", firstRole: "user:agent" },
        {
          host: "box",
          id: "scheduled",
          firstAt: "3000",
          firstKind: "user",
          firstRole: "user:scheduled",
        },
        { host: "box", id: "person", firstAt: "3000", firstKind: "user", firstRole: "user" },
        { host: "box", id: "untimed", firstAt: null, firstKind: "user", firstRole: "user:agent" },
      ];
    return [];
  });
  const result = await readFleetTranscripts(
    store,
    cut,
    ["agent", "scheduled", "person", "untimed"].map((id) => placement(id)),
    readSignal
  );
  const starters = Object.fromEntries(
    ["agent", "scheduled", "person", "untimed"].map((id) => [
      id,
      firstOf(result, id)?.starter ?? null,
    ])
  );
  expect(starters).toEqual({
    agent: "agent",
    scheduled: "scheduled",
    person: null,
    untimed: "agent",
  });
  // A record with no time is still a record: its kind is kept, apart from a read that found none.
  expect(firstOf(result, "untimed")).toEqual({ at: null, kind: "user", starter: "agent" });
});

test("a failed record or call read marks the session's read as failed, not as an older value", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    if (read === "events") throw new Error("Activity source unavailable");
    if (read === "calls")
      return [
        {
          host: "box",
          id: "session",
          at: "12001",
          tool: "bash",
          firstAt: null,
          repeats: "0",
          argumentKind: "empty",
          fields: "0",
        },
      ];
    return [];
  });
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(result.sessions[0]).toMatchObject({
    activity: null,
    call: { at: 12001, repeats: 0 },
    reads: { records: false, calls: true },
  });
  expect(result.coverage).toContainEqual(
    expect.objectContaining({ source: "Fleet transcript activity", host: "box", state: "partial" })
  );
  const calls = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    if (read === "calls") throw new Error("Call source unavailable");
    return [];
  });
  expect(
    (await readFleetTranscripts(calls, cut, [placement("session")], readSignal)).sessions[0]
  ).toMatchObject({
    call: null,
    reads: { records: true, calls: false },
  });
});

test("a session whose records have no time reads as unknown, not as no record", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    if (read === "events")
      return [
        { host: "box", id: "session", activityAt: null, activityKind: null, untimedActivity: "3" },
      ];
    return [];
  });
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(result.sessions[0]).toMatchObject({
    activity: null,
    reads: { records: false, calls: true },
  });
});
