import { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import type { PartialWrite, SurfacePreparation, WriteGeneration } from "../../model";
import { experimentMembershipMigrationSql } from "../../model/experiments";
import { surfaceGenerationRead } from "../../model/surface-steps";
import {
  type BoundParameters,
  type Recording,
  recordSql,
  replaySql,
} from "../../sources/sql-workload";
import { createReader, type Params, type StoreReader } from "../../sources/store";
import { changesSql, migrations, planRead, refresh } from "./storage";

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

describe("where an Experiment refresh starts reading", () => {
  test("with no kept read, it reads yesterday and today, replacing every kept hour", () => {
    expect(planRead(week, null, true)).toEqual({ from: at("2026-12-26T00:00:00Z"), fresh: true });
  });

  test("after a kept read, it reads what the store loaded from the visibility margin before that read", () => {
    expect(planRead(week, kept(at("2026-12-27T12:00:00Z")), true)).toEqual({
      since: at("2026-12-27T11:45:00Z"),
      fresh: false,
    });
    expect(planRead(week, kept(at("2026-12-26T23:50:00Z")), true)).toEqual({
      since: at("2026-12-26T23:35:00Z"),
      fresh: false,
    });
  });

  test("a kept read whose window ended before it observed the store reads from that window's end", () => {
    expect(
      planRead(week, kept(at("2026-12-27T12:00:00Z")), true, at("2026-12-27T11:00:00Z"))
    ).toEqual({ since: at("2026-12-27T10:45:00Z"), fresh: false });
  });

  test("a change of hosts reads from the newest days again", () => {
    expect(planRead(week, kept(at("2026-12-27T12:00:00Z")), false)).toEqual({
      from: at("2026-12-26T00:00:00Z"),
      fresh: true,
    });
  });

  test("after a gap of more than three days, it reads from the newest days again", () => {
    expect(planRead(week, kept(at("2026-12-24T12:00:00Z")), true)).toEqual({
      from: at("2026-12-26T00:00:00Z"),
      fresh: true,
    });
    expect(planRead(week, kept(at("2026-12-24T12:15:00Z")), true).fresh).toBe(false);
  });

  test("a surface whose refreshes only ever failed has no kept read", () => {
    expect(planRead(week, kept(at("2026-12-27T12:00:00Z"), null), true).fresh).toBe(true);
  });

  test("a window shorter than a day starts at its first hour", () => {
    const short = { from: at("2026-12-27T06:40:00Z"), to };
    expect(planRead(short, null, true)).toEqual({ from: at("2026-12-27T06:00:00Z"), fresh: true });
  });
});

const hour = (iso: string) => at(iso);
const day26 = at("2026-12-26T00:00:00Z");
const day27 = at("2026-12-27T00:00:00Z");
const cut = { from: at("2026-12-25T12:15:00Z"), to, observedAt: to, previous: null };
const windowStart = at("2026-12-25T12:00:00Z");

type Read = { label: string; params: Params };
type Answers = Partial<Record<string, (params: Params) => unknown[]>>;

function fakeStore(answers: Answers, reads: Read[]): StoreReader {
  return async function* <T>(sql: string, params: Params, decode: (raw: unknown) => T) {
    const label = sql.match(/^\s*\/\* (experiment:\w+) \*\//)?.[1] ?? sql;
    reads.push({ label, params });
    for (const row of answers[label]?.(params) ?? []) yield decode(row);
  } as StoreReader;
}

// Store rows for the changes read of a refresh after a read kept at 12:00, which reads the batches
// loaded from 11:45 (the visibility margin before it) to the cut's observation at 12:15. Batch 2
// of h1, loaded at 12:00, wrote sessions A and B: it reset A's file (no scope) and only B's usage
// (scope 'usage'), and holds B's one tool call, on 27 December. C's reset is in batch 1, loaded at
// 11:00, before the read; D's in batch 3, loaded at 12:20, after the observation; E's on host h2,
// which the read does not name.
const utc = (iso: string) => `fromUnixTimestamp64Milli(${at(iso)}, 'UTC')`;
const changesRelations: Record<string, string> = {
  "transcripts.loads FINAL": `values('host String, batch Int32, loaded_at DateTime64(3, \\'UTC\\')',
    ('h1', 1, ${utc("2026-12-27T11:00:00Z")}), ('h1', 2, ${utc("2026-12-27T12:00:00Z")}),
    ('h1', 3, ${utc("2026-12-27T12:20:00Z")}), ('h2', 2, ${utc("2026-12-27T12:00:00Z")}))`,
  "events.session_batches": `values('host String, batch Int32, session_id String',
    ('h1', 2, 'A'), ('h1', 2, 'B'), ('h1', 1, 'C'), ('h1', 3, 'D'), ('h2', 2, 'E'))`,
  "transcripts.tool_calls": `values('host String, session_id String, batch Int32, started_at Nullable(DateTime64(3, \\'UTC\\')), ended_at Nullable(DateTime64(3, \\'UTC\\'))',
    ('h1', 'B', 2, ${utc("2026-12-27T11:50:00Z")}, ${utc("2026-12-27T11:55:00Z")}),
    ('h1', 'C', 1, ${utc("2026-12-26T09:00:00Z")}, ${utc("2026-12-26T09:05:00Z")}))`,
  "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String)',
    ('h1', 2, 'A', NULL), ('h1', 2, 'B', 'usage'), ('h1', 1, 'C', NULL), ('h1', 3, 'D', NULL),
    ('h2', 2, 'E', NULL))`,
};

/** The changes read over `changesRelations`, its parameters bound: SQL that reads only inline rows. */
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
  // Outside string literals, no table is left but the inline rows.
  const masked = bound.replace(/'(?:\\.|[^'\\])*'/g, "''");
  if (/\b[a-z_]\w*\.[a-z_]\w*\b|;|\b(?:SETTINGS|FORMAT|INTO)\b/i.test(masked))
    throw new Error("The changes fixture SQL names a store table.");
  return bound;
}

/**
 * The changes read's store: ClickHouse's answers over `changesRelations`, recorded in
 * `testdata/experiment-changes-sql.json`. `ACTIVITY_RECORD_SYNTHETIC_SQL=1 bun test --timeout 60000
 * server/surfaces/experiment/storage.test.ts` with a signed-in `tq` records them again; each
 * recorded read may take up to 25 s, past the test's default timeout.
 */
async function changesFixture() {
  const file = new URL("./testdata/experiment-changes-sql.json", import.meta.url);
  if (process.env.ACTIVITY_RECORD_SYNTHETIC_SQL !== "1") {
    // The recording this test wrote; its shape is the recorder's.
    const replay = replaySql((await Bun.file(file).json()) as Recording[]);
    return { read: replay.read, done: async () => replay.assertUsed() };
  }
  const tq = Bun.which("tq");
  if (!tq) throw new Error("Install tq and sign in to the transcript store to record.");
  const recording = recordSql((sql, params) => {
    const run = Bun.spawnSync(
      [
        tq,
        "sql",
        "--format",
        "JSONEachRow",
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
      // The repository's pinned formatter, as the Overview recorder runs it.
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

/**
 * Runs `run` with a store whose changes read goes through the store reader, over HTTP, to the
 * changes fixture, and whose other reads `fakeStore` answers. `changes` collects the decoded rows
 * of the changes read.
 */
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
      return new Response(await fixture.read(sql, params));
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

/** A read model with the Experiment tables, one member host, and hours read before. */
function model() {
  const db = new Database(":memory:");
  for (const { sql } of migrations) db.exec(sql);
  db.exec(experimentMembershipMigrationSql);
  db.run(
    "INSERT INTO experiment_memberships (experiment_id, host, session_id, started_at, evidence) VALUES ('x', 'h1', 'A', 0, 'path')"
  );
  db.run("INSERT INTO experiment_read_hosts (host) VALUES ('h1')");
  const tool = db.query(
    "INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls) VALUES ('h1', ?, ?, 'git', ?, 1)"
  );
  const cost = db.query(
    "INSERT INTO experiment_cost_hours (host, session_id, hour, usd, unpriced) VALUES ('h1', ?, ?, ?, 0)"
  );
  // An hour before the window, which every refresh drops.
  tool.run("A", hour("2026-12-25T11:00:00Z"), 5);
  cost.run("A", hour("2026-12-25T11:00:00Z"), 0.5);
  for (const [session, iso, ms, usd] of [
    ["A", "2026-12-26T10:00:00Z", 100, 1],
    ["A", "2026-12-27T10:00:00Z", 200, 2],
    ["B", "2026-12-27T11:00:00Z", 300, 3],
  ] as const) {
    tool.run(session, hour(iso), ms);
    cost.run(session, hour(iso), usd);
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
  const last = kept(at("2026-12-27T12:00:00Z"));

  test("reads again only the days and sessions that the batches loaded since that read wrote", async () => {
    const db = model();
    const reads: Read[] = [];
    const store = fakeStore(
      {
        "experiment:changes": () => [
          { host: "h1", sessionId: "A", days: [String(day27)], whole: 0 },
        ],
        "experiment:tools": () => [
          {
            host: "h1",
            sessionId: "A",
            class: "git",
            hour: hour("2026-12-27T10:00:00Z"),
            ms: 250,
            calls: 2,
          },
          {
            host: "h1",
            sessionId: "A",
            class: "tool:read",
            hour: hour("2026-12-27T12:00:00Z"),
            ms: 60,
            calls: 1,
          },
        ],
        "experiment:cost": () => [
          { host: "h1", sessionId: "A", hour: hour("2026-12-26T10:00:00Z"), usd: 1, unpriced: 0 },
          { host: "h1", sessionId: "A", hour: hour("2026-12-27T10:00:00Z"), usd: 2.5, unpriced: 0 },
          { host: "h1", sessionId: "A", hour: hour("2026-12-27T12:00:00Z"), usd: 0.5, unpriced: 1 },
        ],
      },
      reads
    );

    expect(typeof (await prepare(db, store, last))).toBe("function");

    expect(reads.map(({ label }) => label).sort()).toEqual([
      "experiment:changes",
      "experiment:cost",
      "experiment:tools",
    ]);
    const read = (label: string) => reads.find((r) => r.label === label)?.params;
    // From the visibility margin before that read: a batch the read replica showed late is read.
    expect(read("experiment:changes")).toEqual({
      hosts: ["h1"],
      since: at("2026-12-27T11:45:00Z"),
      observed: cut.observedAt,
    });
    // Tool time: the one changed day of the one changed session.
    expect(read("experiment:tools")).toMatchObject({
      hosts: ["h1"],
      from: windowStart,
      to,
      since: "2026-12-27 00:00:00",
      until: "2026-12-27 12:14:59",
      days: ["2026-12-27"],
      keyHosts: ["h1"],
      keySessions: ["A"],
      keyDays: ["2026-12-27"],
    });
    // Cost: the changed session's whole window, as loaded by the cut.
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

    expect(reads.map(({ label }) => label)).toEqual(["experiment:changes"]);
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
          { host: "h1", sessionId: "B", hour: hour("2026-12-27T11:00:00Z"), usd: 4, unpriced: 0 },
        ],
      },
      reads
    );
    await prepare(db, store, last);

    expect(reads.map(({ label }) => label).sort()).toEqual([
      "experiment:changes",
      "experiment:cost",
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

  // The changes read runs over the store rows of `changesRelations`. Fails if it drops its reset
  // selection (A reads none of its days and keeps its old hours), counts a reset with a scope (B
  // reads every day), or counts a reset of a batch outside the read (C, D) or of a host the read
  // does not name (E).
  test("a reset of a session's file reads every day of that session in the window", async () => {
    const db = model();
    const reads: Read[] = [];
    const answers = { "experiment:tools": () => [], "experiment:cost": () => [] };
    await withChangesFixture(answers, reads, async (store, changes) => {
      await prepare(db, store, last, 30_000);
      // In any order: the store does not order the changed sessions.
      expect(changes).toHaveLength(2);
      expect(changes).toEqual(
        expect.arrayContaining([
          { host: "h1", sessionId: "A", days: [], whole: 1 },
          { host: "h1", sessionId: "B", days: [day27], whole: 0 },
        ])
      );
    });

    const tools = reads.find((r) => r.label === "experiment:tools")?.params;
    expect(tools).toMatchObject({ since: "2026-12-25 12:00:00", until: "2026-12-27 12:14:59" });
    const keySessions = (tools?.keySessions ?? []) as string[];
    const keyDays = (tools?.keyDays ?? []) as string[];
    expect(keySessions.map((session, i) => `${session} ${keyDays[i]}`).sort()).toEqual([
      "A 2026-12-25",
      "A 2026-12-26",
      "A 2026-12-27",
      "B 2026-12-27",
    ]);
    const cost = reads.find((r) => r.label === "experiment:cost")?.params;
    const costSessions = (cost?.keySessions ?? []) as string[];
    expect([...costSessions].sort()).toEqual(["A", "B"]);
    // The answers hold no hour of A or B, so none of A's hours is kept, nor B's on the 27th.
    expect(rows(db)).toEqual({ tools: [], costs: [] });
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
    ]);
  });

  test("a session's kept days after its earliest changed day are read again, so a shortened call leaves no stale hour", async () => {
    const db = model();
    const reads: Read[] = [];
    // A's call of 26 December used to run into the 27th; its new version ends on the 26th.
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
    // A cost row at 12:20, in a batch loaded at 12:30: after the first window's end, before its read.
    const loadedAt = at("2026-12-27T12:30:00Z");
    const row = {
      host: "h1",
      sessionId: "A",
      hour: hour("2026-12-27T12:00:00Z"),
      usd: 3,
      unpriced: 0,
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
    await run(second, kept(first.observedAt));
    expect(rows(db).costs.filter(({ hour: h }) => h === row.hour)).toEqual([
      { session: "A", hour: row.hour, usd: 3, unpriced: 0 },
    ]);
  });
});

test("a first Experiment read takes the newest two days of every session and replaces every kept hour", async () => {
  const db = model();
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
        },
      ],
      "experiment:cost": () => [],
    },
    reads
  );
  const result = (await prepare(db, store, null)) as PartialWrite;

  expect(result).toMatchObject({ completeFrom: day26, invalidates: true });
  expect(reads.map(({ label }) => label).sort()).toEqual(["experiment:cost", "experiment:tools"]);
  for (const { params } of reads) {
    expect(params).toMatchObject({ hosts: ["h1"], from: day26, to, observed: cut.observedAt });
    expect(params).not.toHaveProperty("keySessions");
  }
  expect(rows(db).tools.map(({ session }) => session)).toEqual(["C"]);
  expect(rows(db).costs).toEqual([]);
});
