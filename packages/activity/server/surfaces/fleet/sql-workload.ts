import assert from "node:assert/strict";
import type { BoundParameters } from "../../sources/sql-workload";
import type { Param, StoreReader } from "../../sources/store";
import type { FleetPlacement } from "./runtime";
import {
  type FleetTranscripts,
  readFleetTranscripts,
  readHistoryDay,
  sessionKey,
} from "./transcripts";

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
  const store: StoreReader = async function* (sql, params, decode, signal) {
    try {
      assert(/^-- fleet: \w+\n/.test(sql), "Missing Fleet SQL statement name");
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
  // A first refresh reads the live sessions; the history fill then reads the older days.
  const refreshed = await readFleetTranscripts(store, cut, placements, signal);
  if (storeFailure !== undefined) throw storeFailure;
  const full: FleetTranscripts = {
    ...refreshed,
    prices: [...refreshed.prices],
    firsts: [...refreshed.firsts],
  };
  const firstsRead = new Set(refreshed.firsts.flatMap(({ members }) => members.map(sessionKey)));
  for (;;) {
    const day = await readHistoryDay(
      store,
      cut,
      full.sessions,
      full.progress,
      firstsRead,
      signal,
      Infinity
    );
    if (storeFailure !== undefined) throw storeFailure;
    if (!day) break;
    if (day.prices) full.prices.push(day.prices);
    if (day.firsts) full.firsts.push(day.firsts);
    full.progress = day.progress;
  }
  assert.deepEqual(full.sessions.map(({ id }) => id).sort(), sessionIds, "Full pass sessions");
  const byId = new Map(full.sessions.map((row) => [row.id, row]));
  const first = (id: string) =>
    full.firsts.flatMap(({ rows }) => rows).find((row) => row.id === id)?.first ?? null;
  const leaf = byId.get("session");
  assert(leaf, "Missing live session");
  assert.deepEqual(
    first("session"),
    { at: 4000, kind: "assistant", starter: null },
    "First live event"
  );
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
    first("attributed"),
    { at: 2500, kind: "user", starter: "agent" },
    "Agent-attributed first event"
  );
  assert.deepEqual(
    first("child"),
    { at: 12500, kind: "thinking", starter: null },
    "Tree member first event"
  );
  assert.deepEqual(
    first("late-grandchild"),
    { at: 12500, kind: "assistant", starter: null },
    "Empty response as first event"
  );
  assert.equal(byId.get("late-grandchild")?.title, "Helper", "Untitled member named by its role");
  assert.deepEqual(
    first("old-child"),
    { at: 3000, kind: "user", starter: "agent" },
    "A price-only reset keeps records"
  );
  assert.deepEqual(
    full.firsts.flatMap(({ members }) => members.map(({ id }) => id)).sort(),
    sessionIds,
    "Full first-record reads"
  );
  assert.deepEqual(full.progress, { pricesFrom: 0, firstsFrom: 0 }, "Full pass reach");
  assert.deepEqual(
    full.prices.flatMap(({ buckets }) => buckets).toSorted((a, b) => a.id.localeCompare(b.id)),
    [
      { host, id: "ancestor", bucket: 0, usd: 0.5, responses: 1 },
      { host, id: "child", bucket: 0, usd: 1, responses: 1 },
      { host, id: "grandchild", bucket: 0, usd: 3, responses: 1 },
      { host, id: "late-grandchild", bucket: 0, usd: 4, responses: 1 },
      // Reads cover whole hours, so the response at the cut's end, imported before the
      // observation, counts with the rest of its five-minute bucket.
      { host, id: "session", bucket: 0, usd: 1.375, responses: 4 },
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

  // The tables as a refresh prepared before batch 1 was loaded left them: a later refresh reads
  // again the live sessions and the members batch 1 wrote, reset or priced again.
  const stored = {
    members: new Set(full.sessions.map(sessionKey)),
    progress: full.progress,
    since: 19_000,
  };
  const later = await readFleetTranscripts(store, cut, placements, signal, { stored });
  if (storeFailure !== undefined) throw storeFailure;
  const again = [
    "attributed",
    "child",
    "grandchild",
    "late-grandchild",
    "old-child",
    "session",
    "stale-row",
  ];
  assert.deepEqual(
    later.prices.flatMap(({ members }) => (members ?? []).map(({ id }) => id)).sort(),
    again,
    "Later price reads"
  );
  assert.deepEqual(
    later.firsts.flatMap(({ members }) => members.map(({ id }) => id)).sort(),
    again,
    "Later first-record reads"
  );
  assert.deepEqual(later.imports, imports, "Later imports");
}
