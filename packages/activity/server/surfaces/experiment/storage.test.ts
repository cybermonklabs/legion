import { Database } from "bun:sqlite";
import { describe, expect, spyOn, test } from "bun:test";
import assert from "node:assert/strict";
import {
  openModel,
  type PartialWrite,
  type SurfacePreparation,
  surfacePreparation,
  surfaceStepBudgetMs,
  type WriteGeneration,
} from "../../model";
import { experimentMembershipMigrationSql } from "../../model/experiments";
import {
  type HistoryPart,
  prepareSurfaces,
  surfaceGenerationRead,
  writeSurfaces,
} from "../../model/surface-steps";
import { cutHostsSql } from "../../sources/cut-guard";
import { withReplicaScope } from "../../sources/replica";
import {
  type BoundParameters,
  type Recording,
  recordSql,
  replaySql,
} from "../../sources/sql-workload";
import {
  createReader,
  HostCoverageError,
  type Params,
  StoreIncompleteError,
  type StoreReader,
} from "../../sources/store";
import { readyReplicaProjection, storeAnswer } from "../../sources/store.fixture";
import { inline, runOn, storeTest } from "../../sources/store-fixture.test-helper";
import { experimentModel, read } from "./read.fixture";
import {
  changesSql,
  experimentSurface,
  hostLoadsSql,
  hourMs,
  migrations,
  planRead,
  refresh,
  toolHoursSql,
} from "./storage";

const at = (iso: string) => Date.parse(iso);
const to = at("2026-12-27T12:15:00Z");
const week = { from: to - 192 * 3_600_000, to };
const kept = (observedAt: number, generation: string | null = "g1"): SurfacePreparation => ({
  generation,
  observedAt,
  completeFrom: null,
  failedAt: null,
  reason: null,
});
const keptWindow = (readTo: number, from = at("2026-12-19T12:00:00Z")) => ({ from, to: readTo });

describe("where an Experiment refresh starts reading", () => {
  test("with no kept read, it reads yesterday and today, replacing every kept hour", () => {
    expect(planRead(week, null, true, null)).toEqual({
      from: at("2026-12-26T00:00:00Z"),
      fresh: true,
    });
  });

  test("after a kept read, it reads what the store loaded from the visibility margin before that read", () => {
    const observed = at("2026-12-27T12:00:00Z");
    expect(planRead(week, kept(observed), true, keptWindow(observed))).toEqual({
      since: at("2026-12-27T11:45:00Z"),
      fresh: false,
    });
    const late = at("2026-12-26T23:50:00Z");
    expect(planRead(week, kept(late), true, keptWindow(late))).toEqual({
      since: at("2026-12-26T23:35:00Z"),
      fresh: false,
    });
  });

  test("a kept read whose window ended before it observed the store reads from that window's end", () => {
    expect(
      planRead(week, kept(at("2026-12-27T12:00:00Z")), true, keptWindow(at("2026-12-27T11:00:00Z")))
    ).toEqual({ since: at("2026-12-27T10:45:00Z"), fresh: false });
  });

  test("a change of hosts reads from the newest days again", () => {
    const observed = at("2026-12-27T12:00:00Z");
    expect(planRead(week, kept(observed), false, keptWindow(observed))).toEqual({
      from: at("2026-12-26T00:00:00Z"),
      fresh: true,
    });
  });

  test("after a gap of more than three days, it reads from the newest days again", () => {
    const old = at("2026-12-24T12:00:00Z");
    expect(planRead(week, kept(old), true, keptWindow(old))).toEqual({
      from: at("2026-12-26T00:00:00Z"),
      fresh: true,
    });
    const recent = at("2026-12-24T12:15:00Z");
    expect(planRead(week, kept(recent), true, keptWindow(recent)).fresh).toBe(false);
  });

  test("a surface whose refreshes only ever failed has no kept read", () => {
    const observed = at("2026-12-27T12:00:00Z");
    expect(planRead(week, kept(observed, null), true, keptWindow(observed)).fresh).toBe(true);
  });

  test("a window that starts before the kept window's first hour reads from the newest days again", () => {
    const observed = at("2026-12-27T12:00:00Z");
    expect(
      planRead(week, kept(observed), true, keptWindow(observed, at("2026-12-19T13:00:00Z")))
    ).toEqual({ from: at("2026-12-26T00:00:00Z"), fresh: true });
    expect(
      planRead(week, kept(observed), true, keptWindow(observed, at("2026-12-19T11:00:00Z"))).fresh
    ).toBe(false);
  });

  test("a model that keeps no window reads from the newest days again", () => {
    expect(planRead(week, kept(at("2026-12-27T12:00:00Z")), true, null)).toEqual({
      from: at("2026-12-26T00:00:00Z"),
      fresh: true,
    });
  });

  test("a window shorter than a day starts at its first hour", () => {
    const short = { from: at("2026-12-27T06:40:00Z"), to };
    expect(planRead(short, null, true, null)).toEqual({
      from: at("2026-12-27T06:00:00Z"),
      fresh: true,
    });
  });
});

const hour = (iso: string) => at(iso);
const day26 = at("2026-12-26T00:00:00Z");
const day27 = at("2026-12-27T00:00:00Z");
const cut = { from: at("2026-12-25T12:15:00Z"), to, observedAt: to, previous: null };
const windowStart = at("2026-12-25T12:00:00Z");

type Read = { label: string; params: Params };
type Answers = Partial<Record<string, (params: Params) => unknown[]>>;

const committedHost = (host: string) => ({
  host,
  state: "committed",
  loads: 1,
  batch: 1,
  at: 1,
  block: 1,
  hash: "1",
});

function fakeStore(answers: Answers, reads: Read[]): StoreReader {
  return async function* <T>(sql: string, params: Params, decode: (raw: unknown) => T) {
    if (sql === cutHostsSql) {
      const hosts = params.hosts as string[];
      const rows = answers["cut:hosts"]?.(params) ?? hosts.map(committedHost);
      for (const row of rows) yield decode(row);
      return;
    }
    if (sql === hostLoadsSql) return;
    const label = sql.match(/^\s*\/\* (experiment:[\w-]+) \*\//)?.[1] ?? sql;
    reads.push({ label, params });
    const rows = answers[label]?.(params) ?? (label === "experiment:tool-cut" ? [{ rows: 0 }] : []);
    for (const row of rows) yield decode(row);
  } as StoreReader;
}

const utc = (iso: string) => `fromUnixTimestamp64Milli(${at(iso)}, 'UTC')`;
const changesRelations: Record<string, string> = {
  "transcripts.loads FINAL": `values('host String, batch Int32, loaded_at DateTime64(3, \\'UTC\\')',
    ('h1', 1, ${utc("2026-12-27T11:00:00Z")}), ('h1', 2, ${utc("2026-12-27T12:00:00Z")}),
    ('h1', 3, ${utc("2026-12-27T12:15:00Z")}), ('h2', 2, ${utc("2026-12-27T12:00:00Z")}))`,
  "events.session_batches": `values('host String, batch Int32, session_id String',
    ('h1', 2, 'A'), ('h1', 2, 'B'), ('h1', 1, 'C'), ('h1', 3, 'B'), ('h1', 3, 'D'), ('h2', 2, 'E'))`,
  "transcripts.tool_calls": `values('host String, session_id String, batch Int32, started_at Nullable(DateTime64(3, \\'UTC\\')), ended_at Nullable(DateTime64(3, \\'UTC\\'))',
    ('h1', 'B', 3, ${utc("2026-12-27T11:50:00Z")}, ${utc("2026-12-27T11:56:00Z")}),
    ('h1', 'C', 1, ${utc("2026-12-26T09:00:00Z")}, ${utc("2026-12-26T09:05:00Z")}))`,
  "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String)',
    ('h1', 2, 'A', NULL), ('h1', 2, 'A', 'usage'), ('h1', 2, 'B', 'usage'), ('h1', 2, 'G', 'usage'),
    ('h1', 1, 'C', NULL), ('h1', 3, 'D', NULL), ('h2', 2, 'E', NULL),
    ('h1', 1, 'C', 'usage'), ('h1', 3, 'D', 'usage'), ('h2', 2, 'E', 'usage'), ('h1', 4, 'H', 'usage'))`,
  "transcripts.usage": `values('host String, batch Int32, session_id String',
    ('h1', 2, 'B'), ('h1', 2, 'F'), ('h1', 1, 'C'), ('h1', 3, 'D'), ('h2', 2, 'E'), ('h1', 4, 'H'))`,
};

function changesFixtureSql(sql: string, params: BoundParameters) {
  if (!sql.startsWith("/* experiment:changes */"))
    throw new Error("The changes fixture answers only the Experiment changes read.");
  let bound = sql;
  for (const [table, rows] of Object.entries(changesRelations))
    bound = bound.replaceAll(table, `(SELECT * FROM ${rows})`);
  const values = new Map(params);
  bound = bound.replace(/\{(\w+):([^}]+)\}/g, (_, name: string, type: string) => {
    const value = values.get(name);
    const valid =
      type === "Int64"
        ? /^-?\d+$/
        : type === "Array(String)"
          ? /^\[(?:'[\w-]*'(?:,'[\w-]*')*)?\]$/
          : undefined;
    if (value === undefined || !valid?.test(value))
      throw new Error(`Unexpected changes fixture parameter ${name}`);
    return `CAST(${value}, '${type}')`;
  });
  const masked = bound.replace(/'(?:\\.|[^'\\])*'/g, "''");
  if (/\b[a-z_]\w*\.[a-z_]\w*\b|;|\b(?:SETTINGS|FORMAT|INTO)\b/i.test(masked))
    throw new Error("The changes fixture SQL names a store table.");
  return bound;
}

async function changesFixture() {
  const file = new URL("./testdata/experiment-changes-sql.json", import.meta.url);
  if (process.env.ACTIVITY_RECORD_SYNTHETIC_SQL !== "1") {
    const replay = replaySql((await Bun.file(file).json()) as Recording[]);
    return { read: replay.read, done: async () => replay.assertUsed() };
  }
  const clickhouse = process.env.ACTIVITY_CLICKHOUSE ?? Bun.which("clickhouse");
  if (!clickhouse)
    throw new Error("Set ACTIVITY_CLICKHOUSE to a local ClickHouse binary to record.");
  const recording = recordSql((sql, params) => {
    const run = Bun.spawnSync(
      [
        clickhouse,
        "local",
        "--max_threads",
        "2",
        "--output-format",
        "JSONEachRow",
        "--query",
        `${changesFixtureSql(sql, params)} SETTINGS max_execution_time=10`,
      ],
      { stdout: "pipe", stderr: "pipe", timeout: 25_000 }
    );
    if (!run.success) throw new Error(`Synthetic ClickHouse read failed: ${run.stderr.toString()}`);
    return run.stdout.toString();
  });
  return {
    read: recording.read,
    done: async () => {
      await Bun.write(file, `${JSON.stringify(recording.recordings(), null, 2)}\n`);
      const formatted = Bun.spawnSync(
        ["bunx", "@biomejs/biome@2.5.15", "format", "--write", file.pathname],
        { stdout: "pipe", stderr: "pipe" }
      );
      if (!formatted.success) {
        throw new Error(`Biome could not format the recording: ${formatted.stderr.toString()}`);
      }
    },
  };
}

async function withChangesFixture(
  answers: Answers,
  reads: Read[],
  run: (store: StoreReader, changes: unknown[]) => Promise<void>
) {
  const fixture = await changesFixture();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query")).replaceAll("\r\n", "\n");
      form.delete("query");
      const params = [...form].map(([key, value]): [string, string] => [
        key.slice("param_".length),
        String(value),
      ]);
      return storeAnswer(await fixture.read(sql, params));
    },
  });
  try {
    const reader = createReader({ TRANSCRIPT_STORE_URL: server.url.href });
    const fake = fakeStore(answers, reads);
    const changes: unknown[] = [];
    const store: StoreReader = async function* (sql, params, decode, signal, executionSeconds) {
      if (sql !== changesSql) {
        yield* fake(sql, params, decode, signal, executionSeconds);
        return;
      }
      reads.push({ label: "experiment:changes", params });
      for await (const row of reader(sql, params, decode, signal, executionSeconds)) {
        changes.push(row);
        yield row;
      }
    };
    await run(store, changes);
    await fixture.done();
  } finally {
    await server.stop(true);
  }
}

function model() {
  const db = new Database(":memory:");
  for (const { sql } of migrations) db.exec(sql);
  db.exec(experimentMembershipMigrationSql);
  db.run(
    "INSERT INTO experiment_memberships (experiment_id, host, session_id, started_at, evidence) VALUES ('x', 'h1', 'A', 0, 'path')"
  );
  db.run("INSERT INTO experiment_read_hosts (host) VALUES ('h1')");
  db.run(
    "INSERT INTO experiment_read_window (id, read_from, read_to, tool_cut) VALUES (1, ?, ?, ?)",
    [windowStart, to, to]
  );
  db.run("INSERT INTO experiment_call_snapshot VALUES (?, ?)", ["g1", to]);
  const slice = db.query("INSERT INTO experiment_tool_slices VALUES ('h1', ?, ?, 'git', ?)");
  const point = db.query("INSERT INTO experiment_cost_points VALUES ('h1', ?, ?, ?)");
  const tool = db.query(
    `INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls, observed_at)
     VALUES ('h1', ?, ?, 'git', ?, 1, ?)`
  );
  const cost = db.query(
    "INSERT INTO experiment_cost_hours (host, session_id, hour, usd, unpriced) VALUES ('h1', ?, ?, ?, 0)"
  );
  tool.run("A", hour("2026-12-25T11:00:00Z"), 5, to);
  cost.run("A", hour("2026-12-25T11:00:00Z"), 0.5);
  slice.run("A", hour("2026-12-25T11:00:00Z"), "[[0,5,1]]");
  point.run("A", hour("2026-12-25T11:00:00Z"), "[[0,0.5]]");
  for (const [session, iso, ms, usd] of [
    ["A", "2026-12-26T10:00:00Z", 100, 1],
    ["A", "2026-12-27T10:00:00Z", 200, 2],
    ["B", "2026-12-27T11:00:00Z", 300, 3],
  ] as const) {
    tool.run(session, hour(iso), ms, to);
    cost.run(session, hour(iso), usd);
    slice.run(session, hour(iso), JSON.stringify([[0, ms, 1]]));
    point.run(session, hour(iso), JSON.stringify([[0, usd]]));
  }
  return db;
}

function rows(db: Database) {
  return {
    tools: db
      .query<{ session: string; hour: number; class: string; ms: number; calls: number }, []>(
        "SELECT session_id AS session, hour, class, ms, calls FROM experiment_tool_hours ORDER BY session_id, hour, class"
      )
      .all(),
    costs: db
      .query<{ session: string; hour: number; usd: number; unpriced: number }, []>(
        "SELECT session_id AS session, hour, usd, unpriced FROM experiment_cost_hours ORDER BY session_id, hour"
      )
      .all(),
  };
}

async function prepare(
  db: Database,
  store: StoreReader,
  last: SurfacePreparation | null,
  timeoutMs = 5_000
) {
  const [step] = refresh(store);
  if (step === undefined) throw new Error("The Experiment surface has no refresh step.");
  const result = await step.prepare(cut, AbortSignal.timeout(timeoutMs), {
    db,
    generation: surfaceGenerationRead(db, "experiment_memberships"),
    last,
    budgetEndsAt: Date.now() + 60_000,
  });
  const write: WriteGeneration = typeof result === "function" ? result : result.write;
  db.transaction(() => write(db, "g2"))();
  return result;
}

describe("an Experiment refresh after a kept read", () => {
  const last = kept(to);

  test("reads the complete tool window of a changed session and keeps other sessions' rows", async () => {
    const db = model();
    const reads: Read[] = [];
    const store = fakeStore(
      {
        "experiment:changes": () => [{ host: "h1", sessionId: "A", days: [], whole: 1 }],
        "experiment:tools": () => [
          {
            host: "h1",
            sessionId: "A",
            class: "git",
            hour: hour("2026-12-26T10:00:00Z"),
            ms: 100,
            calls: 1,
            slices: [[0, 100, 1]],
          },
          {
            host: "h1",
            sessionId: "A",
            class: "git",
            hour: hour("2026-12-27T10:00:00Z"),
            ms: 250,
            calls: 2,
            slices: [
              [0, 100, 1],
              [200, 350, 1],
            ],
          },
          {
            host: "h1",
            sessionId: "A",
            class: "tool:read",
            hour: hour("2026-12-27T12:00:00Z"),
            ms: 60,
            calls: 1,
            slices: [[0, 60, 1]],
          },
        ],
        "experiment:cost": () => [
          {
            host: "h1",
            sessionId: "A",
            hour: hour("2026-12-26T10:00:00Z"),
            usd: 1,
            unpriced: 0,
            points: [[0, 1]],
          },
          {
            host: "h1",
            sessionId: "A",
            hour: hour("2026-12-27T10:00:00Z"),
            usd: 2.5,
            unpriced: 0,
            points: [[0, 2.5]],
          },
          {
            host: "h1",
            sessionId: "A",
            hour: hour("2026-12-27T12:00:00Z"),
            usd: 0.5,
            unpriced: 1,
            points: [
              [0, 0.5],
              [1, null],
            ],
          },
        ],
      },
      reads
    );

    expect(typeof (await prepare(db, store, last))).toBe("function");

    expect(reads.map(({ label }) => label).sort()).toEqual([
      "experiment:changes",
      "experiment:cost",
      "experiment:tool-cut",
      "experiment:tools",
    ]);
    const read = (label: string) => reads.find((r) => r.label === label)?.params;
    expect(read("experiment:changes")).toEqual({
      hosts: ["h1"],
      since: at("2026-12-27T12:00:00Z"),
      observed: cut.observedAt,
    });
    expect(read("experiment:tools")).toMatchObject({
      hosts: ["h1"],
      from: windowStart,
      to,
      observed: cut.observedAt,
      since: "2026-12-25T12:00:00.000Z",
      until: "2026-12-27T12:15:00.000Z",
      days: ["2026-12-25", "2026-12-26", "2026-12-27"],
      keyHosts: ["h1", "h1", "h1"],
      keySessions: ["A", "A", "A"],
      keyDays: ["2026-12-25", "2026-12-26", "2026-12-27"],
    });
    expect(read("experiment:cost")).toMatchObject({
      hosts: ["h1"],
      from: windowStart,
      to,
      observed: cut.observedAt,
      keyHosts: ["h1"],
      keySessions: ["A"],
    });

    expect(rows(db)).toEqual({
      tools: [
        { session: "A", hour: hour("2026-12-26T10:00:00Z"), class: "git", ms: 100, calls: 1 },
        { session: "A", hour: hour("2026-12-27T10:00:00Z"), class: "git", ms: 250, calls: 2 },
        { session: "A", hour: hour("2026-12-27T12:00:00Z"), class: "tool:read", ms: 60, calls: 1 },
        { session: "B", hour: hour("2026-12-27T11:00:00Z"), class: "git", ms: 300, calls: 1 },
      ],
      costs: [
        { session: "A", hour: hour("2026-12-26T10:00:00Z"), usd: 1, unpriced: 0 },
        { session: "A", hour: hour("2026-12-27T10:00:00Z"), usd: 2.5, unpriced: 0 },
        { session: "A", hour: hour("2026-12-27T12:00:00Z"), usd: 0.5, unpriced: 1 },
        { session: "B", hour: hour("2026-12-27T11:00:00Z"), usd: 3, unpriced: 0 },
      ],
    });
  });

  test("with nothing loaded since that read, it reads no tool time or cost and keeps every hour of the window", async () => {
    const db = model();
    const reads: Read[] = [];
    const before = rows(db);
    await prepare(db, fakeStore({ "experiment:changes": () => [] }, reads), last);

    expect(reads.map(({ label }) => label)).toEqual([
      "experiment:tool-cut",
      "experiment:changes",
      "experiment:tool-cut",
    ]);
    expect(rows(db)).toEqual({
      tools: before.tools.filter(({ hour }) => (hour as number) >= windowStart),
      costs: before.costs.filter(({ hour }) => (hour as number) >= windowStart),
    });
  });

  test("a session written without tool calls reads only its cost, and keeps its tool hours", async () => {
    const db = model();
    const reads: Read[] = [];
    const store = fakeStore(
      {
        "experiment:changes": () => [{ host: "h1", sessionId: "B", days: [], whole: 0 }],
        "experiment:cost": () => [
          {
            host: "h1",
            sessionId: "B",
            hour: hour("2026-12-27T11:00:00Z"),
            usd: 4,
            unpriced: 0,
            points: [[0, 4]],
          },
        ],
      },
      reads
    );
    await prepare(db, store, last);

    expect(reads.map(({ label }) => label).sort()).toEqual([
      "experiment:changes",
      "experiment:cost",
      "experiment:tool-cut",
      "experiment:tool-cut",
    ]);
    const { tools, costs } = rows(db);
    expect(tools).toContainEqual({
      session: "B",
      hour: hour("2026-12-27T11:00:00Z"),
      class: "git",
      ms: 300,
      calls: 1,
    });
    expect(costs).toContainEqual({
      session: "B",
      hour: hour("2026-12-27T11:00:00Z"),
      usd: 4,
      unpriced: 0,
    });
  });

  test("rebuilds tool days after a newer revision replaces the current row and leaves usage-only tools alone", async () => {
    const db = model();
    const costHour = hour("2026-12-27T11:00:00Z");
    db.run(
      `INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls, observed_at)
       VALUES ('h1', 'F', ?, 'git', 400, 1, ?), ('h1', 'G', ?, 'git', 500, 1, ?)`,
      [costHour, to, costHour, to]
    );
    db.run(
      "INSERT INTO experiment_cost_hours (host, session_id, hour, usd, unpriced) VALUES ('h1', 'F', ?, 1.75, 0), ('h1', 'G', ?, 2.75, 0)",
      [costHour, costHour]
    );
    const reads: Read[] = [];
    const answers: Answers = {
      "experiment:tools": () => [],
      "experiment:cost": ({ keySessions }) =>
        (keySessions as string[]).includes("F")
          ? [
              {
                host: "h1",
                sessionId: "F",
                hour: costHour,
                usd: 5.25,
                unpriced: 0,
                points: [[0, 5.25]],
              },
            ]
          : [],
    };
    await withChangesFixture(answers, reads, async (store, changes) => {
      await prepare(db, store, last, 30_000);
      expect(rows(db).costs).toEqual([{ session: "F", hour: costHour, usd: 5.25, unpriced: 0 }]);
      expect(changes).toHaveLength(4);
      expect(changes).toEqual(
        expect.arrayContaining([
          { host: "h1", sessionId: "A", days: [], whole: 1 },
          { host: "h1", sessionId: "B", days: [], whole: 1 },
          { host: "h1", sessionId: "F", days: [], whole: 0 },
          { host: "h1", sessionId: "G", days: [], whole: 0 },
        ])
      );
    });

    const toolReads = reads.filter((r) => r.label === "experiment:tools");
    expect(toolReads).toHaveLength(1);
    const tools = toolReads[0]?.params;
    expect(tools).toMatchObject({
      since: "2026-12-25T12:00:00.000Z",
      until: "2026-12-27T12:15:00.000Z",
      observed: cut.observedAt,
    });
    const keySessions = (tools?.keySessions ?? []) as string[];
    const keyDays = (tools?.keyDays ?? []) as string[];
    expect(keySessions.map((session, i) => `${session} ${keyDays[i]}`).sort()).toEqual([
      "A 2026-12-25",
      "A 2026-12-26",
      "A 2026-12-27",
      "B 2026-12-25",
      "B 2026-12-26",
      "B 2026-12-27",
    ]);
    const cost = reads.find((r) => r.label === "experiment:cost")?.params;
    const costSessions = (cost?.keySessions ?? []) as string[];
    expect([...costSessions].sort()).toEqual(["A", "B", "F", "G"]);
    expect(rows(db).tools).toEqual([
      { session: "F", hour: costHour, class: "git", ms: 400, calls: 1 },
      { session: "G", hour: costHour, class: "git", ms: 500, calls: 1 },
    ]);
  });

  test("a day the batches wrote outside the window is not read", async () => {
    const db = model();
    const reads: Read[] = [];
    const store = fakeStore(
      {
        "experiment:changes": () => [
          { host: "h1", sessionId: "A", days: [String(at("2026-12-20T00:00:00Z"))], whole: 0 },
        ],
        "experiment:cost": () => [],
      },
      reads
    );
    await prepare(db, store, last);

    expect(reads.map(({ label }) => label).sort()).toEqual([
      "experiment:changes",
      "experiment:cost",
      "experiment:tool-cut",
      "experiment:tool-cut",
    ]);
  });

  test("a session's kept days after its earliest changed day are read again, so a shortened call leaves no stale hour", async () => {
    const db = model();
    const reads: Read[] = [];
    const store = fakeStore(
      {
        "experiment:changes": () => [
          { host: "h1", sessionId: "A", days: [String(day26)], whole: 0 },
        ],
        "experiment:tools": () => [
          {
            host: "h1",
            sessionId: "A",
            class: "git",
            hour: hour("2026-12-26T10:00:00Z"),
            ms: 80,
            calls: 1,
            slices: [[0, 80, 1]],
          },
        ],
        "experiment:cost": () => [],
      },
      reads
    );
    await prepare(db, store, last);

    expect(reads.find((r) => r.label === "experiment:tools")?.params).toMatchObject({
      keySessions: ["A", "A"],
      keyDays: ["2026-12-26", "2026-12-27"],
    });
    expect(rows(db).tools.filter(({ session }) => session === "A")).toEqual([
      { session: "A", hour: hour("2026-12-26T10:00:00Z"), class: "git", ms: 80, calls: 1 },
    ]);
  });

  test("a key list longer than the store's form field is read in parts, and kept only when every part succeeds", async () => {
    const sessions = Array.from({ length: 3_000 }, (_, i) => `session-${"x".repeat(60)}-${i}`);
    const changes = () =>
      sessions.map((sessionId) => ({ host: "h1", sessionId, days: [String(day27)], whole: 0 }));
    const field = (values: unknown) => Buffer.byteLength(JSON.stringify(values));

    const db = model();
    const reads: Read[] = [];
    await prepare(db, fakeStore({ "experiment:changes": changes }, reads), last);
    for (const label of ["experiment:tools", "experiment:cost"]) {
      const parts = reads.filter((r) => r.label === label);
      expect(parts.length).toBeGreaterThan(1);
      expect(parts.flatMap(({ params }) => params.keySessions as string[])).toEqual(sessions);
      for (const { params } of parts)
        expect(field(params.keySessions)).toBeLessThanOrEqual(128 * 1024);
    }

    const failing = model();
    const before = rows(failing);
    let tools = 0;
    const store = fakeStore(
      {
        "experiment:changes": changes,
        "experiment:tools": () => {
          tools += 1;
          if (tools === 2) throw new Error("The store refused the second part.");
          return [];
        },
      },
      []
    );
    await expect(prepare(failing, store, last)).rejects.toThrow("second part");
    expect(rows(failing)).toEqual(before);
  });

  test("a host the cut guard does not prove fails the step, and the kept rows stay", async () => {
    for (const [answer, status] of [
      [
        () => [
          { host: "h1", state: "committed", loads: 1, batch: 1, at: 1, block: 1, hash: "1" },
          { host: "h1", state: "open", loads: 1, batch: 2, at: 2, block: 0, hash: "" },
        ],
        "open_load",
      ],
      [
        (() => {
          let checks = 0;
          return () => [
            {
              host: "h1",
              state: "committed",
              loads: ++checks,
              batch: 1,
              at: 1,
              block: 1,
              hash: "1",
            },
          ];
        })(),
        "generation_changed",
      ],
    ] as const) {
      const db = model();
      const before = rows(db);
      const reads: Read[] = [];
      const store = fakeStore(
        {
          "cut:hosts": answer,
          "experiment:changes": () => [{ host: "h1", sessionId: "B", days: [], whole: 0 }],
          "experiment:cost": () => [
            {
              host: "h1",
              sessionId: "B",
              hour: hour("2026-12-27T11:00:00Z"),
              usd: 4,
              unpriced: 0,
              points: [[0, 4]],
            },
          ],
        },
        reads
      );
      const refused = await prepare(db, store, last).then(
        () => null,
        (error: unknown) => error
      );
      expect(refused).toBeInstanceOf(HostCoverageError);
      expect((refused as HostCoverageError).hosts).toEqual([{ host: "h1", status }]);
      expect(rows(db)).toEqual(before);
    }
    const db = model();
    const before = rows(db);
    await prepare(
      db,
      fakeStore(
        {
          "experiment:changes": () => [{ host: "h1", sessionId: "B", days: [], whole: 0 }],
          "experiment:cost": () => [
            {
              host: "h1",
              sessionId: "B",
              hour: hour("2026-12-27T11:00:00Z"),
              usd: 4,
              unpriced: 0,
              points: [[0, 4]],
            },
          ],
        },
        []
      ),
      last
    );
    expect(rows(db)).not.toEqual(before);
  });

  test("an open load at the host check that commits after the cut lets the step read at the same cut", async () => {
    const db = model();
    const before = rows(db);
    let checks = 0;
    let now = cut.observedAt + 60_000;
    const store = fakeStore(
      {
        "cut:hosts": () => [
          { host: "h1", state: "committed", loads: 1, batch: 1, at: 1, block: 1, hash: "1" },
          ...(++checks === 1
            ? [{ host: "h1", state: "open", loads: 1, batch: 2, at: 2, block: 0, hash: "" }]
            : []),
        ],
        "experiment:changes": () => [{ host: "h1", sessionId: "B", days: [], whole: 0 }],
        "experiment:cost": () => [
          {
            host: "h1",
            sessionId: "B",
            hour: hour("2026-12-27T11:00:00Z"),
            usd: 4,
            unpriced: 0,
            points: [[0, 4]],
          },
        ],
      },
      []
    );
    const [step] = refresh(store, {
      openLoadWait: {
        waits: 3,
        intervalMs: 5_000,
        cutAgeMs: 30 * 60_000,
        now: () => now,
        sleep: async (ms) => {
          now += ms;
        },
        log: () => undefined,
      },
    });
    if (step === undefined) throw new Error("The Experiment surface has no refresh step.");
    const result = await step.prepare(cut, AbortSignal.timeout(5_000), {
      db,
      generation: surfaceGenerationRead(db, "experiment_memberships"),
      last,
      budgetEndsAt: Date.now() + 60_000,
    });
    const write: WriteGeneration = typeof result === "function" ? result : result.write;
    db.transaction(() => write(db, "g2"))();
    expect(rows(db)).not.toEqual(before);
    expect(now).toBe(cut.observedAt + 65_000);
  });
});

describe("an Experiment refresh whose last read ended its window before it observed the store", () => {
  test("reads the batches loaded after that window's end, before the read", async () => {
    const db = model();
    const first = {
      from: at("2026-12-27T00:00:00Z"),
      to: at("2026-12-27T12:00:00Z"),
      observedAt: at("2026-12-27T13:00:00Z"),
      previous: null,
    };
    const second = {
      ...first,
      to: at("2026-12-27T13:15:00Z"),
      observedAt: at("2026-12-27T13:15:00Z"),
    };
    const loadedAt = at("2026-12-27T12:30:00Z");
    const row = {
      host: "h1",
      sessionId: "A",
      hour: hour("2026-12-27T12:00:00Z"),
      usd: 3,
      unpriced: 0,
      points: [[0, 3]],
    };
    const store = fakeStore(
      {
        "experiment:changes": (params) =>
          Number(params.since) <= loadedAt && loadedAt < Number(params.observed)
            ? [{ host: "h1", sessionId: "A", days: [], whole: 0 }]
            : [],
        "experiment:cost": (params) => (Number(params.to) > row.hour ? [row] : []),
        "experiment:tools": () => [],
      },
      []
    );
    const [step] = refresh(store);
    if (step === undefined) throw new Error("The Experiment surface has no refresh step.");
    const run = async (cutAt: typeof first, lastRead: SurfacePreparation | null) => {
      const result = await step.prepare(cutAt, AbortSignal.timeout(5_000), {
        db,
        generation: surfaceGenerationRead(db, "experiment_memberships"),
        last: lastRead,
        budgetEndsAt: Date.now() + 60_000,
      });
      db.transaction(() => (typeof result === "function" ? result : result.write)(db, "g"))();
    };
    await run(first, null);
    expect(rows(db).costs.filter(({ hour: h }) => h === row.hour)).toEqual([]);
    await run(second, kept(first.observedAt, "g"));
    expect(rows(db).costs.filter(({ hour: h }) => h === row.hour)).toEqual([
      { session: "A", hour: row.hour, usd: 3, unpriced: 0 },
    ]);
  });
});

test("an Experiment refresh whose window starts before the kept read's window reads the window again", async () => {
  const db = model();
  const first = {
    from: at("2026-12-26T12:00:00Z"),
    to: at("2026-12-27T12:00:00Z"),
    observedAt: at("2026-12-27T12:00:00Z"),
    previous: null,
  };
  const second = { from: at("2026-12-25T12:00:00Z"), to, observedAt: to, previous: null };
  const later = (iso: string) => ({ ...second, to: at(iso), observedAt: at(iso) });
  const call = {
    host: "h1",
    sessionId: "A",
    class: "git",
    hour: hour("2026-12-25T18:00:00Z"),
    ms: 60_000,
    calls: 1,
    slices: [[0, 60_000, 1]],
  };
  const loadedAt = at("2026-12-25T19:00:00Z");
  const reads: Read[] = [];
  const store = fakeStore(
    {
      "experiment:changes": (params) =>
        Number(params.since) <= loadedAt && loadedAt < Number(params.observed)
          ? [{ host: "h1", sessionId: "A", days: [String(hour("2026-12-25T00:00:00Z"))], whole: 0 }]
          : [],
      "experiment:tools": (params) =>
        Number(params.from) <= call.hour && call.hour < Number(params.to) ? [call] : [],
      "experiment:cost": () => [],
    },
    reads
  );
  const [step] = refresh(store);
  if (step === undefined) throw new Error("The Experiment surface has no refresh step.");
  const context = (last: SurfacePreparation | null) => ({
    db,
    generation: surfaceGenerationRead(db, "experiment_memberships"),
    last,
    budgetEndsAt: Date.now() + 60_000,
  });
  const apply = (result: WriteGeneration | HistoryPart) => {
    db.transaction(() => (typeof result === "function" ? result : result.write)(db, "g"))();
    return typeof result === "function" ? null : result.completeFrom;
  };
  const fillHistory = async (readCut: typeof second, completeFrom: number | null) => {
    let from = completeFrom;
    while (from !== null && from > readCut.from) {
      const part = await step.prepareHistory?.(
        readCut,
        AbortSignal.timeout(5_000),
        context({ ...kept(readCut.observedAt, "g"), completeFrom: from })
      );
      if (part == null) throw new Error("The history fill stopped before the window's start.");
      from = apply(part);
    }
  };
  await fillHistory(
    first,
    apply(await step.prepare(first, AbortSignal.timeout(5_000), context(null)))
  );
  expect(rows(db).tools).toEqual([]);

  const widened = await step.prepare(
    second,
    AbortSignal.timeout(5_000),
    context(kept(first.observedAt, "g"))
  );
  expect(typeof widened).toBe("object");
  expect((widened as PartialWrite).completeFrom).toBeGreaterThan(call.hour);
  await fillHistory(second, apply(widened));
  const read = [
    { session: call.sessionId, hour: call.hour, class: call.class, ms: call.ms, calls: call.calls },
  ];
  expect(rows(db).tools).toEqual(read);

  let previous = second.observedAt;
  for (const next of [later("2026-12-27T12:30:00Z"), later("2026-12-27T12:45:00Z")]) {
    reads.length = 0;
    apply(await step.prepare(next, AbortSignal.timeout(5_000), context(kept(previous, "g"))));
    const retained = new Set([previous, second.observedAt]);
    expect(reads.map(({ label }) => label)).toEqual([
      ...[...retained].map(() => "experiment:tool-cut"),
      "experiment:changes",
      "experiment:tools",
      "experiment:cost",
    ]);
    expect(rows(db).tools).toEqual(read);
    previous = next.observedAt;
  }
});

test.each(["first read", "saved hours without call times", "legacy tool observation"] as const)(
  "an Experiment refresh with %s reads the newest two days and replaces saved calls",
  async (kind) => {
    const db = model();
    const last = kind === "first read" ? null : kept(to);
    if (kind === "saved hours without call times") db.run("DELETE FROM experiment_call_snapshot");
    if (kind === "legacy tool observation")
      db.run("UPDATE experiment_read_window SET tool_cut = NULL");
    const reads: Read[] = [];
    const store = fakeStore(
      {
        "experiment:tools": () => [
          {
            host: "h1",
            sessionId: "C",
            class: "git",
            hour: hour("2026-12-26T09:00:00Z"),
            ms: 7,
            calls: 1,
            slices: [[0, 7, 1]],
          },
        ],
        "experiment:cost": () => [],
      },
      reads
    );
    const result = (await prepare(db, store, last)) as PartialWrite;

    expect(result).toMatchObject({ completeFrom: day26, invalidates: true });
    expect(reads.map(({ label }) => label).sort()).toEqual(["experiment:cost", "experiment:tools"]);
    for (const { params } of reads) {
      expect(params).toMatchObject({ hosts: ["h1"], from: day26, to, observed: cut.observedAt });
      expect(params).not.toHaveProperty("keySessions");
    }
    expect(rows(db).tools.map(({ session }) => session)).toEqual(["C"]);
    expect(rows(db).costs).toEqual([]);
    expect(db.query("SELECT session_id, slices FROM experiment_tool_slices").all()).toEqual([
      { session_id: "C", slices: "[[0,7,1]]" },
    ]);
    expect(db.query("SELECT generation, through FROM experiment_call_snapshot").all()).toEqual([
      { generation: "g2", through: to },
    ]);
    db.close();
  }
);

test("the literal fixture refuses an unsubstituted production relation before opening the store", async () => {
  await expect(runOn(toolHoursSql, {})).rejects.toThrow(
    "literal SQL fixture still names a production relation"
  );
});

storeTest("the literal fixture sends both integer bounds to the store", async () => {
  const rows = await runOn(
    "SELECT {from:Int64} AS lo, {to:Int64} AS hi FROM events.fixture",
    { "events.fixture": inline("n UInt8", ["(1)"]) },
    { from: 3_600_200, to: 3_600_550 }
  );
  expect(rows.map(({ lo, hi }) => [Number(lo), Number(hi)])).toEqual([[3_600_200, 3_600_550]]);
});

test("experiment refresh binds whole milliseconds when the window starts inside an hour", async () => {
  using db = model();
  const reads: Read[] = [];
  const [step] = refresh(fakeStore({}, reads));
  assert(step);
  await step.prepare(
    { from: 3_600_200, to: 3_600_550, previous: null },
    new AbortController().signal,
    {
      db,
      generation: surfaceGenerationRead(db, "experiment_memberships"),
      last: null,
      budgetEndsAt: Number.POSITIVE_INFINITY,
    }
  );
  const bounds = reads
    .filter(({ label }) => label === "experiment:tools")
    .map(({ params: { from, to } }) => [from, to]);
  expect(bounds).toEqual([[3_600_000, 3_600_550]]);
  expect(bounds.every(([from, to]) => Number.isInteger(from) && Number.isInteger(to))).toBe(true);
});

const dayRows =
  "host String, session_id String, class String, started UInt8, started_at DateTime64(3, 'UTC'), ended_at DateTime64(3, 'UTC'), day Date";
const hourRows = inline(dayRows, [
  "('h', 's', 'a', 1, '1970-01-01 01:00:00.100', '1970-01-01 01:00:00.700', '1970-01-01')",
  "('h', 's', 'b', 1, '1970-01-01 01:00:00.200', '1970-01-01 01:00:00.300', '1970-01-01')",
  "('h', 's', 'c', 1, '1970-01-01 01:00:00.550', '1970-01-01 01:00:00.600', '1970-01-01')",
  "('h', 's', 'd', 1, '1970-01-01 01:00:00.050', '1970-01-01 01:00:00.200', '1970-01-01')",
]);

async function toolHours(from: number, to: number, rows: string) {
  const hours = await runOn(
    toolHoursSql,
    { "events.tool_call_days_at_cut_v1": rows },
    { from, to }
  );
  return hours
    .map(({ host, sessionId, class: kind, hour, ms, calls }) => ({
      host,
      sessionId,
      kind,
      hour: Number(hour),
      ms: Number(ms),
      calls: Number(calls),
    }))
    .sort((a, b) => a.hour - b.hour || String(a.kind).localeCompare(String(b.kind)));
}

storeTest("experiment tool hours clip both edges and exclude boundary-only calls", async () => {
  expect(await toolHours(3_600_200, 3_600_550, hourRows)).toEqual([
    { host: "h", sessionId: "s", kind: "a", hour: 3_600_000, ms: 350, calls: 0 },
    { host: "h", sessionId: "s", kind: "b", hour: 3_600_000, ms: 100, calls: 1 },
  ]);
});

storeTest("experiment tool hours retain the measured totals for aligned windows", async () => {
  expect(await toolHours(3_600_000, 7_200_000, hourRows)).toEqual([
    { host: "h", sessionId: "s", kind: "a", hour: 3_600_000, ms: 600, calls: 1 },
    { host: "h", sessionId: "s", kind: "b", hour: 3_600_000, ms: 100, calls: 1 },
    { host: "h", sessionId: "s", kind: "c", hour: 3_600_000, ms: 50, calls: 1 },
    { host: "h", sessionId: "s", kind: "d", hour: 3_600_000, ms: 150, calls: 1 },
  ]);
});

storeTest("experiment tool hours count a call that crosses midnight once", async () => {
  const rows = inline(dayRows, [
    "('h', 's', 'a', 1, '1970-01-01 23:59:59.900', '1970-01-02 00:00:00.000', '1970-01-01')",
    "('h', 's', 'a', 0, '1970-01-02 00:00:00.000', '1970-01-02 00:00:00.400', '1970-01-02')",
  ]);
  expect(await toolHours(86_399_850, 86_400_250, rows)).toEqual([
    { host: "h", sessionId: "s", kind: "a", hour: 82_800_000, ms: 100, calls: 1 },
    { host: "h", sessionId: "s", kind: "a", hour: 86_400_000, ms: 250, calls: 0 },
  ]);
});

test.each([
  { cause: "missing", summary: null, expected: null, received: 0 },
  { cause: "short", summary: '{"result_rows":"3"}', expected: 3, received: 2 },
  { cause: "surplus", summary: '{"result_rows":"1"}', expected: 1, received: 2 },
])(
  "the calls refresh keeps the last good write after a $cause row count",
  async ({ summary, expected, received, cause }) => {
    const hour = at("2026-12-27T11:00:00Z");
    const cost = {
      host: "box-1",
      sessionId: "s0",
      hour,
      usd: 1.5,
      unpriced: 0,
      points: [[300, 1.5]],
    };
    const tool = {
      host: "box-1",
      sessionId: "s0",
      hour,
      class: "shell",
      ms: 2400,
      calls: 2,
      slices: [
        [100, 1300, 1],
        [2000, 3200, 1],
      ],
    };
    let refuseCost = false;
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const query = String((await request.formData()).get("query")).replaceAll("\r\n", "\n");
        const headers = { "X-ClickHouse-Server-Display-Name": "call-fixture" };
        const answer = (row?: object) => storeAnswer(row ? JSON.stringify(row) : "", { headers });
        if (query.includes("FROM events.activity_replica_status_v1"))
          return answer(readyReplicaProjection);
        if (query === cutHostsSql) return answer(committedHost("box-1"));
        if (query === hostLoadsSql) return answer();
        if (query.startsWith("/* experiment:tool-cut */")) return answer({ rows: 0 });
        if (query === changesSql)
          return answer({ host: "box-1", sessionId: "s0", days: [], whole: 1 });
        if (query.startsWith("/* experiment:tools */"))
          return answer(refuseCost ? { ...tool, ms: 4800 } : tool);
        if (!query.startsWith("/* experiment:cost */")) return new Response(null, { status: 400 });
        if (!refuseCost) return answer(cost);
        const changes = [
          { ...cost, usd: 9 },
          { ...cost, sessionId: "s1", usd: 6 },
        ];
        const responseHeaders = {
          ...headers,
          ...(summary === null ? {} : { "X-ClickHouse-Summary": summary }),
        };
        return new Response(`${changes.map((row) => JSON.stringify(row)).join("\n")}\n`, {
          headers: responseHeaders,
        });
      },
    });
    const model = openModel(":memory:", migrations);
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const { db } = model;
      db.run(
        `INSERT INTO experiment_memberships (experiment_id, host, session_id, started_at, evidence)
         VALUES ('exp-one', 'box-1', 's0', ?, '["experiment_path"]')`,
        [hour]
      );
      const steps = refresh(createReader({ TRANSCRIPT_STORE_URL: store.url.href }));
      const prepareAndPublish = async (
        generation: string,
        end: number,
        previous: number | null
      ) => {
        const prepared = await prepareSurfaces(
          db,
          surfaceGenerationRead(db, "experiment_memberships"),
          steps,
          { from: week.from, to: end, previous },
          new AbortController().signal,
          surfaceStepBudgetMs
        );
        db.transaction(() => writeSurfaces(db, prepared, generation, end, surfaceStepBudgetMs))();
        return prepared[0];
      };
      const publish = withReplicaScope(prepareAndPublish);
      const costs = db.query(
        "SELECT session_id, usd, unpriced FROM experiment_cost_hours ORDER BY session_id"
      );
      const tools = db.query(
        "SELECT session_id, class, ms, calls FROM experiment_tool_hours ORDER BY session_id"
      );
      const savedTimes = () => [
        db.query("SELECT points FROM experiment_cost_points").all(),
        db.query("SELECT slices FROM experiment_tool_slices").all(),
        db.query("SELECT generation, through FROM experiment_call_snapshot").all(),
      ];

      await publish("g1", to, null);
      const keptCosts = costs.all();
      const keptTools = tools.all();
      expect(keptCosts).toEqual([{ session_id: "s0", usd: 1.5, unpriced: 0 }]);
      expect(keptTools).toEqual([{ session_id: "s0", class: "shell", ms: 2400, calls: 2 }]);
      const keptTimes = savedTimes();
      expect(keptTimes).toEqual([
        [{ points: "[[300,1.5]]" }],
        [{ slices: "[[100,1300,1],[2000,3200,1]]" }],
        [{ generation: "g1", through: to }],
      ]);
      const goodPreparation = surfacePreparation(db, experimentSurface);
      assert(goodPreparation);
      expect(goodPreparation).toEqual({
        generation: "g1",
        observedAt: to,
        completeFrom: at("2026-12-26T00:00:00Z"),
        failedAt: null,
        reason: null,
      });

      refuseCost = true;
      const failedAt = to + hourMs;
      const failure = await publish("g2", failedAt, to);
      expect(costs.all()).toEqual(keptCosts);
      expect(tools.all()).toEqual(keptTools);
      expect(savedTimes()).toEqual(keptTimes);
      expect(errors.mock.calls).toHaveLength(1);
      const error = errors.mock.calls[0]?.[1];
      expect(error).toBeInstanceOf(StoreIncompleteError);
      expect(error).toMatchObject({ rowCountFailure: cause, expected, received });
      const preparation = surfacePreparation(db, experimentSurface);
      assert(preparation?.reason);
      expect(failure).toHaveProperty("reason", preparation.reason);
      expect(preparation).toEqual({
        ...goodPreparation,
        failedAt,
        reason: preparation.reason,
      });
    } finally {
      errors.mockRestore();
      model.close();
      await store.stop(true);
    }
  }
);

test.each(["open", "started"] as const)(
  "a load that is %s withholds calls for its host and pauses history",
  async (kind) => {
    using model = experimentModel(week);
    model.db.run(
      "DELETE FROM experiment_memberships WHERE session_id NOT IN ('measured', 'elsewhere')"
    );
    model.db.run(
      `UPDATE experiment_memberships SET evidence = '["experiment_path"]' WHERE session_id = 'elsewhere'`
    );
    const hour = at("2026-12-27T11:00:00Z");
    const window = { from: hour, to: hour + hourMs };
    let blocked = false;
    let observations = 0;
    const callReads: string[][] = [];
    const store: StoreReader = async function* (sql, params, decode) {
      const hosts = params.hosts as string[];
      if (sql === cutHostsSql) {
        for (const host of hosts) {
          yield decode(committedHost(host));
          if (blocked && kind === "open" && host === "box-1")
            yield decode({ host, state: "open", loads: 1, batch: 2, at: 2, block: 0, hash: "" });
        }
        return;
      }
      if (sql === hostLoadsSql) {
        observations++;
        for (const host of hosts) {
          const held = blocked && host === "box-1";
          yield decode({
            host,
            open: 0,
            starts: held && kind === "started" && observations === 2 ? "8" : "7",
            latest: "9",
          });
        }
        return;
      }
      if (sql === changesSql) {
        for (const [host, sessionId] of [
          ["box-1", "measured"],
          ["box-3", "elsewhere"],
        ])
          yield decode({ host, sessionId, days: [day27], whole: 0 });
        return;
      }
      if (sql.startsWith("/* experiment:tool-cut */")) {
        yield decode({ rows: 0 });
        return;
      }
      callReads.push(hosts);
      const rowHour =
        Math.max(hour, Number(params.from)) < Number(params.to) ? hour : Number(params.from);
      for (const [host, sessionId, usd, ms] of [
        ["box-1", "measured", 11, 2000],
        ["box-3", "elsewhere", 23, 3000],
      ] as const) {
        if (!hosts.includes(host)) continue;
        if (sql.startsWith("/* experiment:cost */")) {
          yield decode({ host, sessionId, hour: rowHour, usd, unpriced: 0, points: [[100, usd]] });
        } else if (sql.startsWith("/* experiment:tools */")) {
          yield decode({
            host,
            sessionId,
            hour: rowHour,
            class: "shell",
            ms,
            calls: 1,
            slices: [[100, 100 + ms, 1]],
          });
        } else {
          throw new Error("Unexpected query in the call fixture.");
        }
      }
    };
    const steps = refresh(store, { openLoadWait: null });
    const generation = surfaceGenerationRead(model.db, "experiment_memberships");
    const publish = async () => {
      observations = 0;
      callReads.length = 0;
      const prepared = await prepareSurfaces(
        model.db,
        generation,
        steps,
        { ...week, previous: null },
        AbortSignal.timeout(5000),
        surfaceStepBudgetMs
      );
      model.db.transaction(() =>
        writeSurfaces(model.db, prepared, "g", week.to, surfaceStepBudgetMs)
      )();
    };
    await publish();
    const step = steps[0];
    const first = surfacePreparation(model.db, experimentSurface);
    assert(step?.prepareHistory && first);
    const history = () =>
      step.prepareHistory?.({ ...week, previous: null }, AbortSignal.timeout(5000), {
        db: model.db,
        generation,
        last: first,
        budgetEndsAt: Date.now() + 5000,
      });
    expect(await history()).not.toBeNull();
    expect(read(model, window).cost?.usd).toBe(11);

    blocked = true;
    observations = 0;
    callReads.length = 0;
    await expect(history()).rejects.toBeInstanceOf(HostCoverageError);
    expect(callReads).toHaveLength(kind === "open" ? 0 : 2);
    await publish();
    expect(surfacePreparation(model.db, experimentSurface)).toMatchObject({
      generation: first.generation,
      observedAt: first.observedAt,
      completeFrom: first.completeFrom,
      reason: expect.stringContaining("a load has not committed"),
    });
    const held = read(model, window);
    const unaffected = read(model, window, ["exp-b"]);
    expect(held.cost).toBeNull();
    expect(held.tools).toMatchObject({
      state: "notRead",
      hosts: ["box-1"],
    });
    if (held.tools.state !== "notRead") throw new Error("Expected unread calls for the held host.");
    expect(held.tools.reason.trim()).toBeTruthy();
    expect(unaffected.cost?.usd).toBe(23);
    expect(unaffected.tools).toMatchObject({
      state: "costed",
      classes: [{ class: "shell", ms: 3000, calls: 1 }],
    });
    expect(callReads).toEqual(
      kind === "open"
        ? []
        : [
            ["box-1", "box-3"],
            ["box-1", "box-3"],
          ]
    );
    model.db.run("DELETE FROM experiment_read_refusals");
    model.db.run("UPDATE surface_preparations SET reason = NULL WHERE surface = ?", [
      experimentSurface,
    ]);
    model.db.run("DELETE FROM experiment_read_hosts WHERE host = 'box-1'");
    const unread = read(model, window);
    if (unread.tools.state !== "notRead")
      throw new Error("Expected unread calls for the missing host.");
    expect(held.tools.reason).not.toBe(unread.tools.reason);

    blocked = false;
    await publish();
    expect(read(model, window).cost?.usd).toBe(11);
  }
);

test("a negative model call withholds cost only in windows containing it", async () => {
  using model = experimentModel(week);
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  const hour = at("2026-12-27T11:00:00Z");
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql === cutHostsSql) {
      for (const host of params.hosts as string[]) yield decode(committedHost(host));
      return;
    }
    if (!sql.startsWith("/* experiment:cost */")) return;
    yield decode({
      host: "box-1",
      sessionId: "measured",
      hour,
      usd: 4.9999995,
      unpriced: 0,
      points: [
        [100, -0.0000005],
        [1000, 5],
      ],
    });
  };
  const prepared = await prepareSurfaces(
    model.db,
    surfaceGenerationRead(model.db, "experiment_memberships"),
    refresh(store),
    { ...week, previous: null },
    AbortSignal.timeout(5000),
    surfaceStepBudgetMs
  );
  model.db.transaction(() =>
    writeSurfaces(model.db, prepared, "g", week.to, surfaceStepBudgetMs)
  )();
  const whole = read(model, { from: hour, to: hour + hourMs });
  const both = read(model, { from: hour + 100, to: hour + 1001 });
  const positive = read(model, { from: hour + 101, to: hour + 1001 });
  expect(whole.tools.state).toBe("costed");
  expect(whole.cost?.usd).toBeNull();
  expect(whole.cost?.usdReason?.trim()).toBeTruthy();
  expect(both.cost).toEqual(whole.cost);
  expect(positive.cost).toMatchObject({ usd: 5, usdReason: null });
});
