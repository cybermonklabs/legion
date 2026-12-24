import { expect, test } from "bun:test";
import type { Params, StoreReader } from "../../sources/store";
import type { FleetPlacement } from "./runtime";
import { readFleetTranscripts } from "./transcripts";

const cut = { from: 10_000, to: 20_000, observedAt: 21_000, previous: null };
const readSignal = new AbortController().signal;
const nativePath = "/native/session.jsonl";
const digest = "a".repeat(64);

function placement(id: string, host = "box", kind: FleetPlacement["kind"] = "box"): FleetPlacement {
  return { host, id, kind, title: null, startedAt: null, node: null, cpu: null, memory: null };
}

function session(id: string, fields: Record<string, unknown> = {}) {
  return { host: "box", id, path: nativePath, format: "omp", machine: null, title: null,
    parentId: null, startedAt: "1000", endedAt: "9000", batch: 1, lines: "3", ...fields };
}

function source(rows: (read: string, params: Params) => unknown[]): StoreReader {
  return async function* <T>(sql: string, params: Params, decode: (raw: unknown) => T, signal: AbortSignal) {
    expect(signal).toBe(readSignal);
    expect(params.observedAt).toBe(cut.observedAt);
    const name = /^-- fleet: (\w+)/.exec(sql)?.[1];
    if (!name) throw new Error("Unrecognized Fleet store statement");
    for (const row of rows(name, params)) yield decode(row);
  };
}

test("retains the first event and recorded parent without promoting a later user input", async () => {
  const store = source((read, { ids, parents }) => {
    if (read === "sessions" && Array.isArray(ids) && ids.includes("session"))
      return [session("session", { parentId: "parent" })];
    if (read === "sessions" && Array.isArray(ids) && ids.includes("parent")) return [session("parent")];
    if (read === "sessions" && Array.isArray(parents) && parents.includes("session"))
      return [session("child", { parentId: "session" })];
    if (read === "events") return [
      { host: "box", id: "session", rawLine: "3", firstAt: "3000", firstKind: "assistant", firstRole: "assistant", activityAt: "15000", activityKind: "tool_result", untimedActivity: "0" },
      { host: "box", id: "parent", rawLine: "3", firstAt: "2000", firstKind: "user", firstRole: "user", activityAt: "2000", activityKind: "user", untimedActivity: "0" },
    ];
    return [];
  });
  const { sessions } = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(sessions.map(({ id }) => id).sort()).toEqual(["child", "parent", "session"]);
  expect(sessions.find(({ id }) => id === "session")).toMatchObject({
    host: "box", parentId: "parent", first: { at: 3000, kind: "assistant", starter: null },
    activity: { at: 15000, kind: "tool_result" },
  });
  expect(sessions.find(({ id }) => id === "parent")?.first?.starter).toBeNull();
});

test("dates a host import without certifying a file and rejects a different native path", async () => {
  const store = source((read, { ids }) => {
    if (read === "sessions" && Array.isArray(ids) && ids.includes("exact")) return [session("exact"),
      session("stale", { path: "/native/stale.jsonl", batch: 2 })];
    if (read === "imports") return [{ host: "box", through: "20000" }];
    if (read === "files") return [
      { host: "box", id: "exact", path: nativePath, batch: 1, bytes: "180", digest },
      { host: "box", id: "stale", path: "/other/stale.jsonl", batch: 2, bytes: "181", digest },
      { host: "box", id: "stale", path: "/native/stale.jsonl", batch: 1, bytes: "181", digest },
    ];
    return [];
  });
  const { sessions, coverage } = await readFleetTranscripts(store, cut, [placement("exact"), placement("stale")], readSignal);
  expect(coverage).toContainEqual({ source: "Fleet transcript imports", host: "box", through: new Date(20_000).toISOString(),
    state: "complete", detail: "Latest committed host import. It does not certify a file." });
  expect(sessions.find(({ id }) => id === "exact")).toMatchObject({ checkedThrough: null, file: { path: nativePath, bytes: 180, digest } });
  expect(sessions.find(({ id }) => id === "stale")).toMatchObject({ checkedThrough: null });
  expect(sessions.find(({ id }) => id === "stale")?.file).toBeUndefined();
});

test("only an exact native machine witnesses a cross-host pod match", async () => {
  const store = source((read, { ids }) => read === "sessions" && Array.isArray(ids) && ids.includes("good") ? [
    session("good", { host: "archive", machine: "pod-a" }),
    session("same-id-only", { host: "archive" }),
    session("wrong-machine", { host: "archive", machine: "pod-b" }),
  ] : []);
  const { sessions } = await readFleetTranscripts(store, cut, [
    placement("good", "pod-a", "pod"), placement("same-id-only", "pod-a", "pod"), placement("wrong-machine", "pod-a", "pod"),
  ], readSignal);
  expect(sessions).toHaveLength(1);
  expect(sessions[0]).toMatchObject({ host: "archive", id: "good", placementHost: "pod-a" });
});

test("decodes per-millisecond prices including priced zero and does not return raw call arguments", async () => {
  const store = source((read, { ids }) => {
    if (read === "sessions" && Array.isArray(ids) && ids.includes("session")) return [session("session")];
    if (read === "calls") return [{ host: "box", id: "session", at: "12001", tool: "bash", firstAt: "10000", repeats: "1", argumentKind: "text", fields: "0" }];
    if (read === "prices") return [
      { host: "box", id: "session", at: "12001", usd: 0.35 },
      { host: "box", id: "session", at: "12002", usd: 0 },
    ];
    return [];
  });
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(result.sessions[0]?.call).toEqual({ at: 12001, tool: "bash", firstAt: 10000,
    repeats: 1, arguments: "Stored command text; not shown here" });
  expect(result.prices).toEqual([{ host: "box", id: "session", at: 12001, usd: 0.35 },
    { host: "box", id: "session", at: 12002, usd: 0 }]);
});

test("rejects unsafe store data instead of publishing it under a valid cut", async () => {
  const store = source((read, { ids }) => {
    if (read === "sessions" && Array.isArray(ids) && ids.includes("session")) return [session("session")];
    if (read === "prices") return [{ host: "box", id: "session", at: "12001", usd: -1 }];
    return [];
  });
  await expect(readFleetTranscripts(store, cut, [placement("session")], readSignal)).rejects.toThrow("invalid Fleet price row");
});

test("retains explicit first-input attribution but does not upgrade an untimed first event", async () => {
  const store = source((read, { ids }) => {
    if (read === "sessions" && Array.isArray(ids) && ids.includes("initial"))
      return [session("initial"), session("untimed")];
    if (read === "events") return [
      { host: "box", id: "initial", rawLine: "1", firstAt: "3000", firstKind: "user", firstRole: "user:agent", activityAt: "3000", activityKind: "user", untimedActivity: "0" },
      { host: "box", id: "untimed", rawLine: "1", firstAt: null, firstKind: "system", firstRole: "unparsed", activityAt: "3900", activityKind: "user", untimedActivity: "0" },
    ];
    return [];
  });
  const { sessions } = await readFleetTranscripts(store, cut, [placement("initial"), placement("untimed")], readSignal);
  expect(sessions.find(({ id }) => id === "initial")?.first?.starter).toBe("Agent-attributed input");
  expect(sessions.find(({ id }) => id === "untimed")?.first).toBeNull();
});

test("a failed activity read leaves positive call evidence but prevents file certification", async () => {
  const store = source((read, { ids }) => {
    if (read === "sessions" && Array.isArray(ids) && ids.includes("session")) return [session("session")];
    if (read === "events") throw new Error("Activity source unavailable");
    if (read === "calls") return [{ host: "box", id: "session", at: "12001", tool: "bash", firstAt: null, repeats: "0", argumentKind: "empty", fields: "0" }];
    if (read === "files") return [{ host: "box", id: "session", path: nativePath, batch: 1, bytes: "180", digest }];
    return [];
  });
  const result = await readFleetTranscripts(store, cut, [placement("session")], readSignal);
  expect(result.sessions[0]?.call).toMatchObject({ at: 12001, repeats: 0 });
  expect(result.sessions[0]?.checkedThrough).toBeNull();
  expect(result.sessions[0]?.file).toBeUndefined();
  expect(result.coverage).toContainEqual(expect.objectContaining({ source: "Fleet transcript activity", host: "box", state: "partial" }));
});
