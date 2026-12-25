import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import type { BoundParameters } from "../../sources/sql-workload";
import type { Param, StoreReader } from "../../sources/store";
import type { FleetPlacement } from "./runtime";
import { readFleetTranscripts } from "./transcripts";

export const recordingsFile = new URL("./testdata/recorded-sql.json", import.meta.url);
export const host = "fixture-box";
export const path = (id: string) => `/native/${id}.jsonl`;
export const sha256 = (text: string) => createHash("sha256").update(text).digest("hex");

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
    title: null,
    startedAt: null,
    node: null,
    cpu: null,
    memory: null,
  };
}

const statements = ["calls", "events", "imports", "members", "sessions", "spend", "tails"];
const sessionIds = ["ancestor", "attributed", "child", "grandchild", "session"];

export async function runFleetSqlWorkload(read: ReadSql) {
  const seen = new Set<string>();
  let storeFailure: unknown;
  const store: StoreReader = async function* (sql, params, decode, signal) {
    try {
      const name = /^-- fleet: (\w+)\n/.exec(sql)?.[1];
      assert(name, "Missing Fleet SQL statement name");
      seen.add(name);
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
  assert.deepEqual([...seen].sort(), statements, "Full pass statements");
  assert.deepEqual(full.sessions.map(({ id }) => id).sort(), sessionIds, "Full pass sessions");
  const leaf = full.sessions.find(({ id }) => id === "session");
  assert(leaf, "Missing live session");
  assert.deepEqual(leaf.first, { at: 4000, kind: "assistant", starter: null }, "First live event");
  assert.deepEqual(leaf.activity, { at: 15100, kind: "user" }, "Latest live activity");
  assert.deepEqual(
    leaf.call,
    { at: 14000, tool: "read", firstAt: 10000, repeats: 1, arguments: "1 argument field" },
    "Latest call and repeats"
  );
  assert.deepEqual(
    leaf.file,
    { path: path("session"), offset: 60, length: 30, sha256: sha256("new") },
    "Latest committed line receipt"
  );
  const attributed = full.sessions.find(({ id }) => id === "attributed");
  assert(attributed, "Missing agent-attributed session");
  assert.deepEqual(
    attributed.first,
    { at: 2500, kind: "user", starter: "Agent-attributed input" },
    "Agent-attributed first event"
  );
  assert.equal(attributed.file, undefined, "Dropped line receipt");
  assert.equal(full.sessions.find(({ id }) => id === "child")?.first, null, "Non-live first event");
  assert.equal(full.spend?.pass, "full");
  assert.deepEqual(full.spend.members.map(({ id }) => id).sort(), sessionIds, "Full spend members");
  assert.deepEqual(
    full.spend.buckets.toSorted((a, b) => a.id.localeCompare(b.id)),
    [
      { host, id: "child", bucket: 0, usd: 1, responses: 1 },
      { host, id: "grandchild", bucket: 0, usd: 2, responses: 1 },
      { host, id: "session", bucket: 0, usd: 0.375, responses: 3 },
    ],
    "Full spend buckets"
  );
  const coverage = [
    {
      source: "Fleet transcript imports",
      host,
      through: new Date(20_000).toISOString(),
      state: "complete",
      detail: "Latest committed host import. It does not certify a file.",
    },
  ];
  assert.deepEqual(full.coverage, coverage, "Full pass import coverage");

  seen.clear();
  const delta = await readFleetTranscripts(store, { ...cut, previous: 18_000 }, placements, signal);
  if (storeFailure !== undefined) throw storeFailure;
  assert.deepEqual([...seen].sort(), statements, "Delta pass statements");
  assert.equal(delta.spend?.pass, "delta");
  assert.deepEqual(
    delta.spend.members.map(({ id }) => id).sort(),
    ["attributed", "child", "session"],
    "Delta spend members"
  );
  assert.deepEqual(
    delta.spend.buckets.map(({ id }) => id).sort(),
    ["child", "session"],
    "Delta spend buckets"
  );
  assert.deepEqual(delta.coverage, coverage, "Delta pass import coverage");
}
