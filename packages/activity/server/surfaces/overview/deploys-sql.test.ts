import { afterAll, expect, test } from "bun:test";
import {
  type BoundParameters,
  type Recording,
  recordSql,
  replaySql,
} from "../../sources/sql-workload";
import type { Param, Params, StoreReader } from "../../sources/store";
import { mergeCommitsByNumberSql, mergeCommitsSql } from "./deploys";

function literal(value: Param): string {
  if (typeof value === "number") return String(value);
  if (typeof value === "string")
    return `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
  return `[${value.map(literal).join(",")}]`;
}

const widgets = "example/widgets";
const at = (clock: string) => Date.parse(`2026-12-20T${clock}Z`);
const observedAt = at("23:30:00");
const sha = (n: number) => n.toString(16).padStart(40, "a");
const stamp = (clock: string) => `'2026-12-20 ${clock}'`;

function closed(
  number: number,
  received: string,
  written: string,
  { repository = widgets, merged = true }: { repository?: string; merged?: boolean } = {}
) {
  const payload = JSON.stringify({
    merged: String(merged),
    merge_commit_sha: merged ? sha(number) : "",
  });
  return `(${literal(repository)},'pr','closed',${number},${literal(payload)},${stamp(received)},${stamp(written)})`;
}

const storedLongBefore = closed(1, "08:00:00", "08:00:01");
const receivedBeforeStoredAfterObservation = closed(2, "23:29:00", "23:31:00");
const receivedAfterObservation = closed(3, "23:31:00", "23:31:01");
const closedUnmerged = closed(4, "09:00:00", "09:00:01", { merged: false });
const otherRepository = closed(5, "09:00:00", "09:00:01", { repository: "example/other" });
const deliveries = [
  storedLongBefore,
  receivedBeforeStoredAfterObservation,
  receivedAfterObservation,
  closedUnmerged,
  otherRepository,
];
const fixtureTables: Record<string, string> = {
  github_deliveries_public: `values('repository String, kind String, action String, number UInt64, payload String, received_at DateTime64(3), written_at DateTime64(3)', ${deliveries.join(", ")})`,
};

const recordingsFile = new URL("./deploys-recorded-sql.json", import.meta.url);
const live = process.env.ACTIVITY_SOURCE_SQL_TEST === "1";

async function runOnClickHouse(sql: string, params: BoundParameters) {
  const values = new Map(params);
  const query = sql
    .replace(/events\.(\w+)/g, (_, table) => {
      const fixture = fixtureTables[table];
      if (!fixture) throw new Error(`No SQL fixture for ${table}`);
      return fixture;
    })
    .replace(/\{(\w+):[^}]+\}/g, (_, name) => {
      const value = values.get(name);
      if (value === undefined) throw new Error(`Unbound query parameter ${name}`);
      return value;
    });
  const proc = Bun.spawn(
    [
      "tq",
      "sql",
      "--format",
      "JSONEachRow",
      `${query} SETTINGS max_memory_usage=1500000000,max_execution_time=15`,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  const [output, errors, status] = await Promise.all([
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
    proc.exited,
  ]);
  if (status !== 0) throw new Error(errors);
  return output;
}

const recorder = recordSql(runOnClickHouse);
const replay = live ? null : replaySql((await Bun.file(recordingsFile).json()) as Recording[]);

const store: StoreReader = async function* (sql, params, decode) {
  const bound = Object.entries(params).map(([name, value]) => [name, literal(value)] as const);
  const ndjson = replay ? replay.read(sql, bound) : await recorder.read(sql, bound);
  for (const line of ndjson.trim().split("\n")) if (line) yield decode(JSON.parse(line));
};

let registered = 0;
let passed = 0;
function sqlTest(name: string, body: () => Promise<void>) {
  registered++;
  test(name, async () => {
    await body();
    passed++;
  });
}

afterAll(async () => {
  if (passed !== registered) return;
  if (replay) replay.assertUsed();
  else if (process.env.ACTIVITY_RECORD_SYNTHETIC_SQL === "1") {
    await Bun.write(recordingsFile, `${JSON.stringify(recorder.recordings(), null, 2)}\n`);
    // The package's lint target checks this file with Biome, so the recording is written in its format.
    const format = [
      process.execPath,
      "x",
      "--no-install",
      "biome",
      "format",
      "--write",
      recordingsFile.pathname,
    ];
    const formatted = Bun.spawnSync(format, { stdout: "pipe", stderr: "pipe" });
    if (!formatted.success)
      throw new Error(`Biome could not format the recording: ${formatted.stderr.toString()}`);
  }
});

async function mergeRows(sql: string, params: Params) {
  const rows: { repo: string; number: number; commit: string; receivedAt: number }[] = [];
  const decode = (raw: unknown) => raw as Record<string, unknown>;
  for await (const row of store(sql, params, decode, new AbortController().signal))
    rows.push({
      repo: String(row.repo),
      number: Number(row.number),
      commit: String(row.commit),
      receivedAt: Number(row.receivedAt),
    });
  return rows.toSorted((a, b) => a.number - b.number);
}

function merges(lower: number) {
  return mergeRows(mergeCommitsSql, { repositories: [widgets], lower, observedAt });
}

sqlTest(
  "a whole read of the merge commits has only the deliveries the store wrote before the observation",
  async () => {
    expect(await merges(0)).toEqual([
      { repo: widgets, number: 1, commit: sha(1), receivedAt: at("08:00:00") },
    ]);
  }
);

sqlTest(
  "a read of the merge commits written since a kept read has no delivery written after the observation",
  async () => {
    expect(await merges(at("23:00:00"))).toEqual([]);
  }
);

sqlTest(
  "a named lookup returns only its credited repository and numbers through the cut",
  async () => {
    expect(
      await mergeRows(mergeCommitsByNumberSql, {
        repository: widgets,
        numbers: [1, 2, 3, 4, 5],
        observedAt,
      })
    ).toEqual([{ repo: widgets, number: 1, commit: sha(1), receivedAt: at("08:00:00") }]);
    expect(
      await mergeRows(mergeCommitsByNumberSql, { repository: widgets, numbers: [5], observedAt })
    ).toEqual([]);
  }
);
