import assert from "node:assert/strict";
import type { BoundParameters } from "../../sources/sql-workload";
import type { Param, StoreReader } from "../../sources/store";
import type { FleetPlacement } from "./runtime";
import { readFleetTranscripts, sessionKey } from "./transcripts";

export const recordingsFile = new URL("./testdata/recorded-sql.json", import.meta.url);
export const host = "fixture-box";

function format(value: Param, nested = false): string {
  if (typeof value === "number") return String(value);
  if (typeof value === "string") {
    const escaped = value
      .replaceAll("\\", "\\\\")
      .replaceAll("'", "\\'")
      .replaceAll("\t", "\\t")
      .replaceAll("\r", "\\r")
      .replaceAll("\n", "\\n")
      .replaceAll("\0", "\\0");
    return nested ? `'${escaped}'` : escaped;
  }
  return `[${value.map((item) => format(item, true)).join(",")}]`;
}

export type ReadSql = (sql: string, params: BoundParameters) => string | Promise<string>;

function live(id: string): FleetPlacement {
  return {
    host,
    id,
    kind: "box",
    registration: "live",
    title: null,
    startedAt: null,
    node: null,
    cpu: null,
    memory: null,
  };
}

const sessionIds = [
  "ancestor",
  "attributed",
  "child",
  "grandchild",
  "late-grandchild",
  "old-child",
  "session",
  "stale-row",
];

export async function runFleetSqlWorkload(read: ReadSql) {
  let storeFailure: unknown;
  let detailed: string[] = [];
  const store: StoreReader = async function* (sql, params, decode, signal) {
    try {
      assert(/^-- fleet: \w+\n/.test(sql), "Missing Fleet SQL statement name");
      if (sql.startsWith("-- fleet: metadata\n") && Array.isArray(params.members))
        detailed.push(...params.members.map((member) => String((member as string[])[1])));
      signal.throwIfAborted();
      const rows = await read(
        sql,
        Object.entries(params).map(([key, value]) => [key, format(value)])
      );
      for (const row of rows.split("\n")) {
        signal.throwIfAborted();
        if (row) yield decode(JSON.parse(row));
      }
    } catch (error) {
      storeFailure ??= error;
      throw error;
    }
  };

  const cut = { from: 10_000, to: 20_000, previous: null, observedAt: 21_000 };
  const placements = [live("session"), live("attributed")];
  const signal = AbortSignal.timeout(120_000);
  const full = await readFleetTranscripts(store, cut, placements, signal);
  if (storeFailure !== undefined) throw storeFailure;
  assert.deepEqual(full.sessions.map(({ id }) => id).sort(), sessionIds, "Full pass sessions");
  const byId = new Map(full.sessions.map((row) => [row.id, row]));
  const leaf = byId.get("session");
  assert(leaf, "Missing live session");
  assert.deepEqual(leaf.first, { at: 4000, kind: "assistant", starter: null }, "First live event");
  assert.deepEqual(leaf.activity, { at: 15100, kind: "user" }, "Latest live activity");
  assert.deepEqual(
    leaf.call,
    {
      at: 14000,
      tool: "read",
      firstAt: 10000,
      repeats: 1,
      arguments: { kind: "object", fields: 1 },
    },
    "Latest call and repeats"
  );
  assert.deepEqual(
    byId.get("attributed")?.first,
    { at: 2500, kind: "user", starter: "agent" },
    "Agent-attributed first event"
  );
  assert.deepEqual(
    byId.get("child")?.first,
    { at: 12500, kind: "thinking", starter: null },
    "Tree member first event"
  );
  assert.deepEqual(
    byId.get("late-grandchild")?.first,
    { at: 12500, kind: "assistant", starter: null },
    "Empty response as first event"
  );
  assert.equal(byId.get("late-grandchild")?.title, "Helper", "Untitled member named by its role");
  assert.deepEqual(
    byId.get("old-child")?.first,
    { at: 3000, kind: "user", starter: "agent" },
    "A price-only reset keeps records"
  );
  assert.deepEqual(
    [byId.get("session"), byId.get("grandchild")].map((row) => [row?.batch, row?.recordReset]),
    [
      [1, 1],
      [1, 0],
    ],
    "Member batch and record reset"
  );
  assert.deepEqual(full.spend.members.map(({ id }) => id).sort(), sessionIds, "Full spend members");
  assert.deepEqual(
    full.spend.buckets.toSorted((a, b) => a.id.localeCompare(b.id)),
    [
      { host, id: "ancestor", bucket: 0, usd: 0.5, responses: 1 },
      { host, id: "child", bucket: 0, usd: 1, responses: 1 },
      { host, id: "grandchild", bucket: 0, usd: 3, responses: 1 },
      { host, id: "late-grandchild", bucket: 0, usd: 4, responses: 1 },
      { host, id: "session", bucket: 0, usd: 0.375, responses: 3 },
      { host, id: "stale-row", bucket: 0, usd: 2, responses: 1 },
    ],
    "Full spend buckets"
  );
  const imports = [{ host, importStarted: 19_000, newestRecord: 15_000 }];
  assert.deepEqual(full.imports, imports, "Full pass imports");
  assert.deepEqual(
    full.coverage.map((entry) => [entry.source, entry.host, entry.through, entry.state]),
    [["Fleet transcript imports", host, new Date(15_000).toISOString(), "partial"]],
    "Full pass import coverage"
  );

  assert.deepEqual(detailed.toSorted(), sessionIds, "Full detail reads");

  // Stored copies as a later refresh finds them, prepared before batch 1 was loaded: batch 1
  // imported the grandchild's prices again, and the child's stored first event is older.
  const stored = {
    nodes: new Map(
      full.sessions.map(({ title, parentId, startedAt, endedAt, batch, recordReset, ...row }) => [
        sessionKey(row),
        {
          title,
          parentId,
          startedAt,
          endedAt,
          batch: row.id === "grandchild" ? 0 : batch,
          recordReset,
        },
      ])
    ),
    priced: new Map(
      full.sessions.map((row) => [sessionKey(row), row.id === "grandchild" ? 0 : row.batch])
    ),
    firsts: new Map(
      full.sessions.map((row) => [sessionKey(row), row.id === "child" ? -1 : row.recordReset])
    ),
    since: 19_000,
  };
  detailed = [];
  const later = await readFleetTranscripts(store, cut, placements, signal, { stored });
  if (storeFailure !== undefined) throw storeFailure;
  assert.deepEqual(
    detailed.toSorted(),
    ["attributed", "child", "grandchild", "late-grandchild", "old-child", "session", "stale-row"],
    "Later detail reads"
  );
  assert.deepEqual(
    later.spend.members.map(({ id }) => id),
    ["grandchild"],
    "Later price reads"
  );
  assert.deepEqual(
    later.firsts.map(({ id }) => id),
    ["child"],
    "Later first-event reads"
  );
  assert.deepEqual(later.imports, imports, "Later imports");
}
