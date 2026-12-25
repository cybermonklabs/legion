import { expect, setSystemTime, test } from "bun:test";
import type { Params, StoreReader } from "../../sources/store";
import type { FleetPlacement } from "./runtime";
import { FleetStoreRowError, readFleetTranscripts, sessionKey } from "./transcripts";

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
    parentId: null,
    startedAt: "1000",
    endedAt: "19000",
    batch: 1,
    recordReset: 0,
    capped: 0,
    ...fields,
  };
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

test("reads the tree's first events for every member, and records and calls only for live sessions", async () => {
  const files: unknown[] = [];
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session"))
      return [session("session", { parentId: "parent" })];
    if (read === "sessions" && live(params, "parent"))
      return [session("parent", { path: "/native/parent.jsonl" })];
    if (read === "members") {
      expect(params.seeds).toEqual(["session", "parent"]);
      return [
        member("parent"),
        member("session", { parentId: "parent" }),
        member("child", { parentId: "session" }),
      ];
    }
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
  const { sessions } = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(sessions.map(({ id }) => id).sort()).toEqual(["child", "parent", "session"]);
  expect(files).toEqual([["box", "session", nativePath]]);
  const byId = new Map(sessions.map((row) => [row.id, row]));
  expect(byId.get("session")).toMatchObject({
    parentId: "parent",
    first: { at: 3000, kind: "thinking", starter: null },
    activity: { at: 15000, kind: "tool_result" },
    reads: { records: true, calls: true },
  });
  expect(byId.get("child")).toMatchObject({
    activity: null,
    first: { at: 4000, kind: "user", starter: "agent" },
  });
  expect(byId.get("parent")?.first).toEqual({ at: 2000, kind: "user", starter: null });
});

test("a live session takes the member read's batch, which counts its resets", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session", { batch: 1 })];
    if (read === "members") return [member("session", { batch: 3 })];
    return [];
  });
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(result.sessions[0]?.batch).toBe(3);
  expect(result.spend.members).toEqual([{ host: "box", id: "session", batch: 3 }]);
});

test("keeps and prices every recorded member, also one whose session row ended before the window", async () => {
  const priced: unknown[] = [];
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "root")) return [session("root")];
    if (read === "members")
      return [
        member("root"),
        member("ended", { parentId: "root", endedAt: "5000" }),
        member("inside", { parentId: "ended" }),
        member("ended-leaf", { parentId: "root", endedAt: "4000" }),
      ];
    if (read === "spend") priced.push(...ids(params, "members"));
    return [];
  });
  const result = await readFleetTranscripts(store, cut, [placement("root")], readSignal);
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
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "root")) return [session("root")];
    if (read === "members")
      return [member("root"), member("deep", { parentId: "root", capped: 1 })];
    return [];
  });
  const result = await readFleetTranscripts(store, cut, [placement("root")], readSignal);
  expect(result.coverage).toContainEqual(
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
    if (read === "members") {
      expect(params.seeds).toEqual(["child", "shared", "right-root"]);
      return [];
    }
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
    if (read === "members")
      return [member("session"), member("child", { parentId: "session", batch: 4 })];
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
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(result.sessions.find(({ id }) => id === "session")?.call).toEqual({
    at: 12001,
    tool: "bash",
    firstAt: 10000,
    repeats: 1,
    arguments: { kind: "object", fields: 2 },
  });
  expect(result.spend).toEqual({
    members: [
      { host: "box", id: "session", batch: 1 },
      { host: "box", id: "child", batch: 4 },
    ],
    buckets: [
      { host: "box", id: "session", bucket: 0, usd: 0.35, responses: 2 },
      { host: "box", id: "child", bucket: 0, usd: 0, responses: 1 },
    ],
  });
});

test("reads prices and first events only for members whose stored copy is older", async () => {
  const statements: string[] = [];
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    if (read === "members")
      return [
        member("session", { batch: 2, recordReset: 1 }),
        member("child", { parentId: "session" }),
      ];
    if (read === "spend") expect(params.members).toEqual([["box", "session"]]);
    if (read === "firsts") expect(params.members).toEqual([["box", "session"]]);
    return [];
  }, statements);
  const stored = {
    priced: new Map([
      [sessionKey({ host: "box", id: "session" }), 1],
      [sessionKey({ host: "box", id: "child" }), 1],
    ]),
    firsts: new Map([
      [sessionKey({ host: "box", id: "session" }), 0],
      [sessionKey({ host: "box", id: "child" }), 0],
    ]),
  };
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal, {
    stored,
  });
  expect(result.spend.members).toEqual([{ host: "box", id: "session", batch: 2 }]);
  expect(result.firsts).toEqual([{ host: "box", id: "session", recordReset: 1 }]);
  expect(statements.filter((name) => name === "spend" || name === "firsts").sort()).toEqual([
    "firsts",
    "spend",
  ]);
  const current = {
    ...stored,
    priced: new Map([...stored.priced, [sessionKey({ host: "box", id: "session" }), 2]]),
  };
  const idle: string[] = [];
  const unchanged = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    if (read === "members")
      return [member("session", { batch: 2 }), member("child", { parentId: "session" })];
    return [];
  }, idle);
  const quiet = await readFleetTranscripts(unchanged, cut, [placement("session")], readSignal, {
    stored: current,
  });
  expect(quiet.spend.members).toEqual([]);
  expect(idle).not.toContain("spend");
  expect(idle).not.toContain("firsts");
});

test("a fill larger than one budget reads live sessions first, then the newest, and leaves the rest", async () => {
  const start = Date.parse("2026-12-25T00:00:00Z");
  setSystemTime(new Date(start));
  try {
    const old = Array.from({ length: 1_600 }, (_, i) =>
      member(`old-${String(i).padStart(4, "0")}`, {
        parentId: "session",
        endedAt: String(2_000 + i),
      })
    );
    const parts: (readonly unknown[])[] = [];
    const store = source((read, params) => {
      if (read === "sessions" && live(params, "session")) return [session("session")];
      if (read === "members") return [member("session", { endedAt: null }), ...old];
      if (read === "spend") {
        parts.push(ids(params, "members"));
        setSystemTime(new Date(start + 60_000));
      }
      return [];
    });
    const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal, {
      fillUntil: start + 30_000,
    });
    expect(parts).toHaveLength(1);
    expect(parts[0]?.[0]).toEqual(["box", "session"]);
    expect(parts[0]?.[1]).toEqual(["box", "old-1599"]);
    expect(parts[0]).toHaveLength(1_500);
    expect(result.spend.members).toHaveLength(1_500);
    expect(result.coverage).toContainEqual(
      expect.objectContaining({ source: "Fleet recorded spend", state: "partial" })
    );
  } finally {
    setSystemTime();
  }
});

test("a failed price read keeps the roster, reads no prices and marks spend partial", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "session")) return [session("session")];
    if (read === "members") return [member("session")];
    if (read === "spend") throw new Error("Spend source unavailable");
    return [];
  });
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(result.spend).toEqual({ members: [], buckets: [] });
  expect(result.sessions).toHaveLength(1);
  expect(result.coverage).toContainEqual(
    expect.objectContaining({ source: "Fleet recorded spend", state: "partial" })
  );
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

test("names a starter only from an explicit attribution of a timed first input", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && live(params, "agent"))
      return ["agent", "scheduled", "person", "untimed"].map((id) => session(id));
    if (read === "members")
      return ["agent", "scheduled", "person", "untimed"].map((id) => member(id));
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
  const { sessions } = await readFleetTranscripts(
    store,
    cut,
    ["agent", "scheduled", "person", "untimed"].map((id) => placement(id)),
    readSignal
  );
  const starters = Object.fromEntries(
    sessions.map(({ id, first }) => [id, first?.starter ?? null])
  );
  expect(starters).toEqual({ agent: "agent", scheduled: "scheduled", person: null, untimed: null });
  expect(sessions.find(({ id }) => id === "untimed")?.first).toBeNull();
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
