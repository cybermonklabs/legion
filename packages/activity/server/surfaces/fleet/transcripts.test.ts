import { expect, test } from "bun:test";
import type { Params, StoreReader } from "../../sources/store";
import type { FleetPlacement } from "./runtime";
import { readFleetTranscripts, spendPass } from "./transcripts";

const cut = { from: 10_000, to: 20_000, observedAt: 21_000, previous: null };
const readSignal = new AbortController().signal;
const nativePath = "/native/session.jsonl";
const sha256 = "a".repeat(64);

function placement(id: string, host = "box", kind: FleetPlacement["kind"] = "box"): FleetPlacement {
  return { host, id, kind, title: null, startedAt: null, node: null, cpu: null, memory: null };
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

function member(id: string, root: string, fields: Record<string, unknown> = {}) {
  return {
    host: "box",
    id,
    root,
    title: null,
    parentId: null,
    startedAt: "1000",
    endedAt: "9000",
    batch: 1,
    changed: 1,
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

test("keeps the first event apart from the recorded parent and reads activity only for live sessions", async () => {
  const files: unknown[] = [];
  const store = source((read, params) => {
    if (read === "sessions" && ids(params, "ids").includes("session"))
      return [session("session", { parentId: "parent" })];
    if (read === "sessions" && ids(params, "ids").includes("parent"))
      return [session("parent", { path: "/native/parent.jsonl" })];
    if (read === "members") {
      expect(params).toMatchObject({
        seeds: ["session", "parent"],
        roots: ["parent", "parent"],
        since: 0,
      });
      return [
        member("parent", "parent"),
        member("session", "parent", { parentId: "parent" }),
        member("child", "parent", { parentId: "session" }),
      ];
    }
    if (read === "events") {
      files.push(...ids(params, "files"));
      return [
        {
          host: "box",
          id: "session",
          rawLine: "3",
          firstAt: "3000",
          firstKind: "assistant",
          firstRole: "assistant",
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
  expect(sessions.find(({ id }) => id === "session")).toMatchObject({
    host: "box",
    parentId: "parent",
    first: { at: 3000, kind: "assistant", starter: null },
    activity: { at: 15000, kind: "tool_result" },
  });
  expect(sessions.find(({ id }) => id === "parent")?.first).toBeNull();
  expect(sessions.find(({ id }) => id === "child")).toMatchObject({
    parentId: "session",
    activity: null,
    first: null,
  });
});

test("dates a host import without certifying a file and offers only the exact revision's last line", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && ids(params, "ids").includes("exact"))
      return [session("exact"), session("stale", { path: "/native/stale.jsonl", batch: 2 })];
    if (read === "tails") {
      expect(params.versions).toEqual([
        ["box", "exact", nativePath, "1", "3"],
        ["box", "stale", "/native/stale.jsonl", "2", "3"],
      ]);
      return [
        { host: "box", id: "exact", path: nativePath, offset: "120", length: "59", sha256 },
        {
          host: "box",
          id: "stale",
          path: "/other/stale.jsonl",
          offset: "120",
          length: "59",
          sha256,
        },
      ];
    }
    if (read === "imports") return [{ host: "box", through: "20000" }];
    return [];
  });
  const { sessions, coverage } = await readFleetTranscripts(
    store,
    cut,
    [placement("exact"), placement("stale")],
    readSignal
  );
  expect(coverage).toContainEqual({
    source: "Fleet transcript imports",
    host: "box",
    through: new Date(20_000).toISOString(),
    state: "complete",
    detail: "Latest committed host import. It does not certify a file.",
  });
  expect(sessions.find(({ id }) => id === "exact")).toMatchObject({
    checkedThrough: null,
    file: { path: nativePath, offset: 120, length: 59, sha256 },
  });
  expect(sessions.find(({ id }) => id === "stale")?.file).toBeUndefined();
});

test("only an exact native machine witnesses a cross-host pod match", async () => {
  const store = source((read, params) =>
    read === "sessions" && ids(params, "ids").includes("good")
      ? [
          session("good", { host: "archive", machine: "pod-a" }),
          session("same-id-only", { host: "archive" }),
          session("wrong-machine", { host: "archive", machine: "pod-b" }),
        ]
      : []
  );
  const { sessions } = await readFleetTranscripts(
    store,
    cut,
    [
      placement("good", "pod-a", "pod"),
      placement("same-id-only", "pod-a", "pod"),
      placement("wrong-machine", "pod-a", "pod"),
    ],
    readSignal
  );
  expect(sessions).toHaveLength(1);
  expect(sessions[0]).toMatchObject({ host: "archive", id: "good", placementHost: "pod-a" });
});

test("summarizes the last call without its arguments and returns spend for the members read", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && ids(params, "ids").includes("session")) return [session("session")];
    if (read === "members")
      return [
        member("session", "session"),
        member("child", "session", { parentId: "session", batch: 4 }),
      ];
    if (read === "calls")
      return [
        {
          host: "box",
          id: "session",
          at: "12001",
          tool: "bash",
          firstAt: "10000",
          repeats: "1",
          argumentKind: "text",
          fields: "0",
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
    arguments: "Stored command text; not shown here",
  });
  expect(result.spend).toEqual({
    pass: "full",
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

test("between full passes reads spend only for members a new batch touched", async () => {
  const delta = { ...cut, previous: 20_500 };
  expect(spendPass(delta)).toBe("delta");
  expect(spendPass({ ...delta, previous: 3_599_000, observedAt: 3_601_000, to: 3_601_000 })).toBe(
    "full"
  );
  expect(spendPass(cut)).toBe("full");
  const statements: string[] = [];
  const quiet = source((read, params) => {
    if (read === "sessions" && ids(params, "ids").includes("session")) return [session("session")];
    if (read === "members") {
      expect(params.since).toBe(20_500);
      return [member("session", "session", { changed: 0 })];
    }
    return [];
  }, statements);
  expect(
    (await readFleetTranscripts(quiet, delta, [placement("session")], readSignal)).spend
  ).toEqual({ pass: "delta", members: [], buckets: [] });
  expect(statements).not.toContain("spend");
});

test("a failed spend read keeps the roster and marks spend partial", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && ids(params, "ids").includes("session")) return [session("session")];
    if (read === "members") return [member("session", "session")];
    if (read === "spend") throw new Error("Spend source unavailable");
    return [];
  });
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(result.spend).toBeNull();
  expect(result.sessions).toHaveLength(1);
  expect(result.coverage).toContainEqual(
    expect.objectContaining({ source: "Fleet recorded spend", state: "partial" })
  );
});

test("rejects unsafe store data instead of publishing it under a valid cut", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && ids(params, "ids").includes("session")) return [session("session")];
    if (read === "imports") return [{ host: "box", through: "-1" }];
    return [];
  });
  await expect(
    readFleetTranscripts(store, cut, [placement("session")], readSignal)
  ).rejects.toThrow("invalid Fleet import row");
});

test("retains explicit first-input attribution but does not upgrade an untimed first event", async () => {
  const store = source((read, params) => {
    if (read === "sessions" && ids(params, "ids").includes("initial"))
      return [session("initial"), session("untimed")];
    if (read === "events")
      return [
        {
          host: "box",
          id: "initial",
          rawLine: "1",
          firstAt: "3000",
          firstKind: "user",
          firstRole: "user:agent",
          activityAt: "3000",
          activityKind: "user",
          untimedActivity: "0",
        },
        {
          host: "box",
          id: "untimed",
          rawLine: "1",
          firstAt: null,
          firstKind: "user",
          firstRole: "user:agent",
          activityAt: "3900",
          activityKind: "user",
          untimedActivity: "0",
        },
      ];
    return [];
  });
  const { sessions } = await readFleetTranscripts(
    store,
    cut,
    [placement("initial"), placement("untimed")],
    readSignal
  );
  expect(sessions.find(({ id }) => id === "initial")?.first?.starter).toBe(
    "Agent-attributed input"
  );
  expect(sessions.find(({ id }) => id === "untimed")?.first).toBeNull();
});

test("a failed activity read leaves positive call evidence but prevents file certification", async () => {
  const statements: string[] = [];
  const store = source((read, params) => {
    if (read === "sessions" && ids(params, "ids").includes("session")) return [session("session")];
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
    if (read === "tails")
      return [{ host: "box", id: "session", path: nativePath, offset: "0", length: "59", sha256 }];
    return [];
  }, statements);
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(result.sessions[0]?.call).toMatchObject({ at: 12001, repeats: 0 });
  expect(result.sessions[0]?.file).toBeUndefined();
  expect(statements).not.toContain("tails");
  expect(result.coverage).toContainEqual(
    expect.objectContaining({ source: "Fleet transcript activity", host: "box", state: "partial" })
  );
});
