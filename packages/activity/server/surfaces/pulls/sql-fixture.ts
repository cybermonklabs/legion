import type { Database } from "bun:sqlite";
import assert from "node:assert/strict";
import { createHandler } from "../../http";
import { type BoundParameters, recordSql } from "../../sources/sql-workload";
import { createReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import type { SurfaceModule } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";
import { pullsDetailSchema, pullsListSchema } from "./contract";
import { migrations } from "./schema";
import { queries } from "./source";
import { refresh } from "./storage";

type ReadSql = (sql: string, params: BoundParameters) => string | Promise<string>;

const repo = "demo/pull-receipts";
const day = "2026-12-23";
const at = (clock: string, date = day) => Date.parse(`${date}T${clock}Z`);
const first = { from: at("00:00:00.000"), to: at("21:00:00.000"), observedAt: at("21:00:00.000") };
const second = { from: first.from, to: at("21:03:41.187"), observedAt: at("21:03:41.187") };
const run = "9007199254740993";
const runJob = "9007199254740994";
const checkJob = "9007199254740995";
const checkRun = "9007199254740996";
const otherPullJob = "9007199254741001";

const sources: Sources = {
  async *issues() {
    for (const key of ["DEMO-2", "DEMO-3"])
      yield { key, project: "DEMO", title: null, status: null, ancestors: ["DEMO-1"] };
  },
  async *memberships() {},
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

const quote = (value: string) => `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
const stamp = (time: number | null) =>
  time === null ? "NULL" : quote(new Date(time).toISOString().replace("T", " ").replace("Z", ""));
const iso = (time: number) => new Date(time).toISOString().replace(".000Z", "Z");

// The producer writes every pull request and review payload value as a string.
const pullPayload = (number: number, updated: number, fields: Record<string, string>) =>
  JSON.stringify({
    action: "edited",
    author: "fixture-author[bot]",
    base_ref: "main",
    draft: "false",
    head_sha: "a1b2c3",
    kind: "pr",
    merged: "false",
    number: String(number),
    repo,
    state: "open",
    title: "Example change",
    updated_at: iso(updated),
    url: `https://github.com/${repo}/pull/${number}`,
    ...fields,
  });
const reviewPayload = (number: number, id: string, state: string, submitted: number) =>
  JSON.stringify({
    action: "submitted",
    author: "fixture-reviewer[bot]",
    commit_id: "a1b2c3",
    head_sha: "a1b2c3",
    kind: "review",
    number: String(number),
    parent_kind: "pr",
    repo,
    review_id: id,
    state,
    submitted_at: iso(submitted),
    title: "Example change",
  });
// Check run IDs are JSON numbers, wider than a double holds exactly.
const checksPayload = (number: number, runs: [string, string, string][]) =>
  `{"kind":"checks","repo":"${repo}","number":"${number}","sha":"a1b2c3","check_runs":[${runs
    .map(
      ([id, name, conclusion]) =>
        `{"name":"${name}","id":${id},"conclusion":"${conclusion}","app_id":15368}`
    )
    .join(",")}],"generation":1}`;

const deliveries: [string, number, string, string, number, string][] = [
  [
    repo,
    7,
    "pr",
    "opened",
    at("22:00:00.000", "2026-12-22"),
    pullPayload(7, at("22:00:00.000", "2026-12-22"), { action: "opened", draft: "true" }),
  ],
  [
    repo,
    7,
    "pr",
    "edited",
    at("23:00:00.000", "2026-12-22"),
    pullPayload(7, at("23:00:00.000", "2026-12-22"), { draft: "true" }),
  ],
  [
    repo,
    7,
    "pr",
    "enqueued",
    at("22:10:00.000", "2026-12-22"),
    pullPayload(7, at("22:10:00.000", "2026-12-22"), { action: "enqueued", draft: "true" }),
  ],
  [
    repo,
    7,
    "pr",
    "auto_merge_enabled",
    at("22:30:00.000", "2026-12-22"),
    pullPayload(7, at("22:30:00.000", "2026-12-22"), {
      action: "auto_merge_enabled",
      draft: "true",
    }),
  ],
  [
    repo,
    7,
    "pr",
    "enqueued",
    at("16:20:00.000"),
    pullPayload(7, at("16:20:00.000"), { action: "enqueued", draft: "true" }),
  ],
  [
    repo,
    7,
    "pr",
    "dequeued",
    at("21:01:00.000"),
    pullPayload(7, at("16:20:00.000"), {
      action: "dequeued",
      draft: "true",
      head_sha: "d4e5f6",
      reason: "CI_FAILURE",
    }),
  ],
  [
    repo,
    7,
    "pr",
    "edited",
    at("16:10:10.000"),
    pullPayload(7, at("16:10:09.000"), { draft: "true" }),
  ],
  [
    repo,
    7,
    "review",
    "submitted",
    at("16:10:19.827"),
    reviewPayload(7, "102", "approved", at("16:10:15.000")),
  ],
  [
    repo,
    7,
    "review",
    "submitted",
    at("21:30:00.000"),
    reviewPayload(7, "103", "changes_requested", at("21:29:59.000")),
  ],
  [
    repo,
    7,
    "checks",
    "",
    at("16:10:19.827"),
    checksPayload(7, [
      [checkJob, "Example job", "failure"],
      ["555", "Other repository job", "failure"],
    ]),
  ],
  [
    repo,
    7,
    "checks",
    "",
    at("16:10:30.000"),
    checksPayload(7, [
      [checkJob, "Example job", "failure"],
      ["555", "Other repository job", "success"],
    ]),
  ],
  [
    repo,
    8,
    "pr",
    "closed",
    at("15:00:01.000"),
    pullPayload(8, at("15:00:00.000"), { action: "closed", state: "closed" }),
  ],
  [
    repo,
    10,
    "checks",
    "",
    at("16:11:00.000"),
    checksPayload(10, [[otherPullJob, "Other pull job", "success"]]),
  ],
  [
    repo,
    10,
    "review",
    "submitted",
    at("21:02:00.000"),
    reviewPayload(10, "110", "changes_requested", at("21:01:59.000")),
  ],
  [
    "Demo/Pull-Receipts",
    11,
    "pr",
    "closed",
    at("14:00:01.000"),
    pullPayload(11, at("14:00:00.000"), { action: "closed", merged: "true", state: "closed" }),
  ],
  [
    repo,
    99,
    "pr",
    "opened",
    at("16:00:00.000"),
    pullPayload(99, at("16:00:00.000"), { action: "opened" }),
  ],
];

type Run = [string, number, string, string, string, number, number, number[]];
const runs: Run[] = [
  [run, 1, "", "queued", "Example workflow", at("16:10:16.500"), at("16:10:17.000"), [7]],
  [run, 2, "", "in_progress", "Example workflow", at("16:10:18.000"), at("16:10:18.500"), [7]],
  [run, 3, "failure", "completed", "Example workflow", at("16:10:20.000"), at("16:10:20.500"), []],
  [
    "9007199254740997",
    3,
    "success",
    "completed",
    "Same head without a link",
    at("16:10:22.000"),
    at("16:10:22.500"),
    [],
  ],
  [checkRun, 3, "failure", "completed", "Merge queue", at("16:10:21.000"), at("16:10:21.500"), []],
];

type Job = [string, string, string, string, string, number, number, number];
const jobs: Job[] = [
  [
    repo,
    runJob,
    run,
    "Linked job",
    "success",
    at("16:10:18.700"),
    at("16:10:19.000"),
    at("16:10:19.500"),
  ],
  [
    repo,
    checkJob,
    checkRun,
    "Example job",
    "failure",
    at("16:10:20.900"),
    at("16:10:21.000"),
    at("21:01:00.000"),
  ],
  [
    repo,
    "9007199254740999",
    "9007199254740997",
    "Unlinked job",
    "success",
    at("16:10:22.900"),
    at("16:10:23.000"),
    at("16:10:23.500"),
  ],
  [
    repo,
    otherPullJob,
    "9007199254741002",
    "Other pull job",
    "success",
    at("16:11:59.000"),
    at("16:12:00.000"),
    at("16:12:00.500"),
  ],
  [
    "demo/other-repo",
    "555",
    "556",
    "Other repository job",
    "failure",
    at("16:10:23.900"),
    at("16:10:24.000"),
    at("16:10:24.500"),
  ],
];

const utc = "DateTime64(3, \\'UTC\\')";

/**
 * Synthetic store relations in the production encodings, with a negative case for each exact
 * join: a run of the same head without a pull request link, a job whose ID another repository's
 * check lists, a check whose job belongs to another pull request, a review received after the
 * cutoff, an uncredited pull request, and a repository name in mixed case.
 */
const relations: Record<string, string> = {
  "events.issue_pull_requests_public": `values('project String, issue_key String, repo String, number UInt64, merged_at Nullable(${utc}), closed_at Nullable(${utc})',
    ('DEMO', 'DEMO-2', '${repo}', 7, NULL, NULL),
    ('DEMO', 'DEMO-2', '${repo}', 8, ${stamp(at("15:00:00.000"))}, NULL),
    ('DEMO', 'DEMO-3', '${repo}', 10, NULL, NULL),
    ('DEMO', 'DEMO-3', '${repo}', 11, NULL, NULL))`,
  "events.github_deliveries_public": `values('repository String, number UInt64, kind String, action String, fact_key String, received_at ${utc}, written_at ${utc}, payload String',
    ${deliveries
      .map(
        ([repository, number, kind, action, received, payload]) =>
          `(${quote(repository)}, ${number}, '${kind}', '${action}', 'fact-${kind}-${number}-${received}', ${stamp(received)}, ${stamp(received + 500)}, ${quote(payload)})`
      )
      .join(",\n    ")})`,
  "events.ci_runs_public": `values('repository String, run_id UInt64, run_attempt UInt32, action_rank UInt8, delivery_id String, name String, head_sha String, conclusion String, status String, run_started_at Nullable(${utc}), created_at Nullable(${utc}), received_at ${utc}, written_at ${utc}, pull_requests Array(UInt64)',
    ${runs
      .map(
        ([id, rank, conclusion, status, name, received, written, pulls]) =>
          `('${repo}', ${id}, 1, ${rank}, 'run-${id}-${rank}', '${name}', 'a1b2c3', '${conclusion}', '${status}', ${stamp(at("16:10:16.400"))}, ${stamp(at("16:10:16.400"))}, ${stamp(received)}, ${stamp(written)}, [${pulls.join(",")}])`
      )
      .join(",\n    ")})`,
  "events.ci_jobs_public": `values('repository String, job_id UInt64, run_id UInt64, run_attempt UInt32, name String, head_sha String, conclusion String, status String, started_at Nullable(${utc}), completed_at Nullable(${utc}), created_at Nullable(${utc}), received_at ${utc}, written_at ${utc}, action_rank UInt8, delivery_id String',
    ${jobs
      .map(
        ([repository, id, runId, name, conclusion, started, received, written]) =>
          `('${repository}', ${id}, ${runId}, 1, '${name}', 'a1b2c3', '${conclusion}', 'completed', ${stamp(started)}, NULL, NULL, ${stamp(received)}, ${stamp(written)}, 4, 'job-${id}')`
      )
      .join(",\n    ")})`,
};

const emitted = new Set<string>([
  queries.credits,
  queries.changed,
  ...Object.values(queries.partition),
  ...Object.values(queries.listed),
]);

const parameterShapes: Record<string, RegExp> = {
  Int64: /^-?\d+$/,
  UInt64: /^\d+$/,
  "Array(String)": /^\[(?:'[a-z0-9_./-]+'(?:,'[a-z0-9_./-]+')*)?\]$/,
  "Array(UInt64)": /^\[(?:\d+(?:,\d+)*)?\]$/,
};

/**
 * The emitted SQL with each store relation replaced by its synthetic rows and each parameter bound
 * inline, refusing SQL that could read any other relation.
 */
export function syntheticQuery(sql: string, params: BoundParameters) {
  assert(emitted.has(sql), "The Pulls recorder accepts only emitted Pulls source SQL.");
  const inline = sql.replace(/\bevents\.\w+/g, (name) => {
    const rows = relations[name];
    assert(rows, `No synthetic relation for ${name}`);
    return `(SELECT * FROM ${rows})`;
  });
  const masked = inline.replace(/'(?:\\.|[^'\\])*'|\/\*[^*]*\*\//g, (text) =>
    " ".repeat(text.length)
  );
  for (const [, operand, call] of masked.matchAll(
    /(?<!(?:ARRAY|BOTH)\s+)\b(?:FROM|JOIN)\s+([\w.]+)(\s*\()?/gi
  ))
    assert(
      operand !== undefined &&
        !operand.includes(".") &&
        (call === undefined || operand === "values"),
      `The synthetic query reads a relation outside its inline rows: ${operand}`
    );
  const values = new Map(params);
  return inline.replace(/\{(\w+):([^}]+)\}/g, (_, name: string, type: string) => {
    const value = values.get(name);
    assert(value !== undefined, `Missing synthetic parameter ${name}`);
    assert(parameterShapes[type]?.test(value), `Unexpected synthetic ${type} parameter ${name}`);
    return `CAST(${value}, '${type}')`;
  });
}

function readClickHouse(tq: string, sql: string) {
  const output = Bun.spawnSync(
    [
      tq,
      "sql",
      "--format",
      "JSONEachRow",
      `${sql}\nSETTINGS max_execution_time = 30, max_memory_usage = 1500000000`,
    ],
    { stdout: "pipe", stderr: "pipe", timeout: 60_000 }
  );
  assert(
    output.success,
    `Synthetic ClickHouse read failed (${output.exitCode}): ${output.stderr.toString()}`
  );
  return output.stdout.toString();
}

export interface PullsFixture {
  db: Database;
  generation: string;
  /** The Pulls queries the second, incremental refresh sent, with the pull requests it listed. */
  secondReads: string[];
  fetch: (request: Request) => Promise<Response>;
}

/**
 * Serve `read` as the store, publish a full refresh and then an incremental one through the real
 * reader and writer, and give the published read model to `use`.
 */
export async function runPullsSqlFixture<T>(
  read: ReadSql,
  use: (fixture: PullsFixture) => T | Promise<T>,
  routes: SurfaceModule["routes"] = () => []
) {
  let error: unknown;
  let reads: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      try {
        const fields = await request.formData();
        const sql = fields.get("query");
        assert(typeof sql === "string");
        fields.delete("query");
        const params = Array.from(fields, ([key, value]): [string, string] => {
          assert(key.startsWith("param_") && typeof value === "string");
          return [key.slice(6), value];
        });
        const name = /^\/\* pulls:(\w+) \*\//.exec(sql)?.[1] ?? sql.slice(0, 40);
        const listed = params.find(([key]) => key === "numbers")?.[1];
        const numbers = listed?.slice(1, -1).split(",").map(Number);
        reads.push(numbers ? `${name}:${numbers.sort((a, b) => a - b).join(",")}` : name);
        // The multipart transport encodes newlines as CRLF; the source SQL uses LF.
        return new Response(await read(sql.replaceAll("\r\n", "\n"), params));
      } catch (cause) {
        error ??= cause;
        return new Response("Fixture SQL failed", { status: 500 });
      }
    },
  });
  const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href });
  const registry = registerSurfaces([{ routes, migrations, refresh }], store);
  const model = registry.openWriter(":memory:");
  try {
    const signal = AbortSignal.timeout(120_000);
    await model.refresh(sources, first, signal);
    reads = [];
    const { id } = await model.refresh(sources, second, signal);
    if (error !== undefined) throw error;
    return await use({
      db: model.db,
      generation: id,
      secondReads: reads,
      fetch: createHandler(registry.routes({ model, sources })),
    });
  } catch (cause) {
    throw error ?? cause;
  } finally {
    model.close();
    await server.stop(true);
  }
}

function events(db: Database, number: number) {
  return db
    .query(
      "SELECT id, kind, outcome, native, visible, until FROM pulls_event WHERE repo = ? AND number = ? ORDER BY id, visible"
    )
    .all(repo, number);
}

const version = (
  id: string,
  kind: string,
  outcome: string,
  native: number | null,
  visible: number,
  until: number | null = null
) => ({ id, kind, outcome, native, visible, until });

/** The Pulls tables the two refreshes publish from the synthetic relations. */
export function checkRefresh({ db, secondReads }: PullsFixture) {
  const listed = ["github", "runs", "checks", "jobs"].map((name) => `${name}:7,10`);
  assert.deepEqual(secondReads, ["credits", "changed", ...listed]);
  const attempt = `attempt:${run}:1`;
  const started = at("16:10:16.400");
  assert.deepEqual(events(db, 7), [
    version(attempt, "request", "queued", started, at("16:10:16.500"), at("16:10:18.000")),
    version(attempt, "attempt", "in_progress", started, at("16:10:18.000"), at("16:10:20.000")),
    version(attempt, "attempt", "failure", started, at("16:10:20.000")),
    version("check:555", "unresolved", "failure", null, at("16:10:19.827")),
    version(
      `check:${checkJob}`,
      "unresolved",
      "failure",
      null,
      at("16:10:19.827"),
      at("16:10:21.000")
    ),
    version("decision:102", "decision", "approved", at("16:10:15.000"), at("16:10:19.827")),
    version(`job:${runJob}`, "job", "success", at("16:10:18.700"), at("16:10:19.000")),
    version(`job:${checkJob}`, "job", "failure", at("16:10:20.900"), at("16:10:21.000")),
    version("review:102", "review", "approved", at("16:10:15.000"), at("16:10:19.827")),
  ]);
  assert.deepEqual(events(db, 10), [
    version(
      `check:${otherPullJob}`,
      "unresolved",
      "success",
      null,
      at("16:11:00.000"),
      at("16:12:00.000")
    ),
    version(
      "decision:110",
      "decision",
      "changes_requested",
      at("21:01:59.000"),
      at("21:02:00.000")
    ),
    version(`job:${otherPullJob}`, "job", "success", at("16:11:59.000"), at("16:12:00.000")),
    version("review:110", "review", "changes_requested", at("21:01:59.000"), at("21:02:00.000")),
  ]);
  assert.deepEqual(
    db
      .query(
        "SELECT number, state, received, head_sha FROM pulls_snapshot ORDER BY number, received"
      )
      .all(),
    [
      { number: 7, state: "draft", received: at("22:30:00.000", "2026-12-22"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: at("23:00:00.000", "2026-12-22"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: at("16:10:10.000"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: at("16:20:00.000"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: at("21:01:00.000"), head_sha: "d4e5f6" },
      { number: 8, state: "closed", received: at("15:00:01.000"), head_sha: "a1b2c3" },
      { number: 11, state: "merged", received: at("14:00:01.000"), head_sha: "a1b2c3" },
    ]
  );
  assert.deepEqual(
    db
      .query(
        "SELECT number, action, reason, native, received FROM pulls_queue ORDER BY number, received"
      )
      .all(),
    [
      {
        number: 7,
        action: "auto_merge_enabled",
        reason: "",
        native: at("22:30:00.000", "2026-12-22"),
        received: at("22:30:00.000", "2026-12-22"),
      },
      {
        number: 7,
        action: "enqueued",
        reason: "",
        native: at("16:20:00.000"),
        received: at("16:20:00.000"),
      },
      {
        number: 7,
        action: "dequeued",
        reason: "CI_FAILURE",
        native: at("16:20:00.000"),
        received: at("21:01:00.000"),
      },
    ]
  );
  assert.deepEqual(
    db
      .query(
        "SELECT number, github_head, hold_kind, hold_label, hold_outcome, hold_at, hold_received FROM pulls_pull WHERE hold_kind IS NOT NULL ORDER BY number"
      )
      .all(),
    [
      {
        number: 7,
        github_head: "d4e5f6",
        hold_kind: "queue",
        hold_label: "CI_FAILURE",
        hold_outcome: "dequeued",
        hold_at: null,
        hold_received: at("21:01:00.000"),
      },
      {
        number: 10,
        github_head: null,
        hold_kind: "review",
        hold_label: "fixture-reviewer[bot]",
        hold_outcome: "changes_requested",
        hold_at: at("21:01:59.000"),
        hold_received: at("21:02:00.000"),
      },
    ]
  );
  assert.deepEqual(db.query("SELECT number, state FROM pulls_pull ORDER BY number").all(), [
    { number: 7, state: "draft" },
    { number: 8, state: "merged" },
    { number: 10, state: "unknown" },
    { number: 11, state: "merged" },
  ]);
}

/** The list, and the detail of a pull request on both sides of its review's receipt. */
export async function checkRoutes({ fetch, generation }: PullsFixture) {
  async function get(path: string, params: Record<string, string>) {
    const query = new URLSearchParams({
      root: "DEMO-1",
      from: new Date(at("16:10:14.000")).toISOString(),
      to: new Date(at("16:10:17.000")).toISOString(),
      ...params,
    });
    const response = await fetch(
      new Request(`http://localhost${path}?${query}`, {
        headers: { "Tailscale-User-Login": "fixture@example.com" },
      })
    );
    const body: unknown = await response.json();
    assert.equal(response.status, 200, JSON.stringify(body));
    return body;
  }
  const observedAt = new Date(second.observedAt).toISOString();
  const list = pullsListSchema.parse(await get("/api/pulls", { observedAt }));
  assert.deepEqual(list.rows.map(({ number, state, issues }) => [number, state, issues]).sort(), [
    [10, "unknown", ["DEMO-3"]],
    [11, "merged", ["DEMO-3"]],
    [7, "draft", ["DEMO-2"]],
    [8, "merged", ["DEMO-2"]],
  ]);
  const detail = async (cutoff: string) =>
    pullsDetailSchema
      .parse(
        await get("/api/pulls/detail", {
          repo,
          number: "7",
          generation,
          observedAt: new Date(at(cutoff)).toISOString(),
        })
      )
      .events.map(({ id }) => id);
  assert(!(await detail("16:10:19.826")).includes("review:102"));
  assert((await detail("16:10:19.827")).includes("review:102"));
}

if (import.meta.main) {
  const tq = Bun.which("tq");
  assert(
    tq,
    "Install tq and sign in to the transcript store, then run `bun server/surfaces/pulls/sql-fixture.ts` from packages/activity to re-record recorded-sql.json."
  );
  const recording = recordSql((sql, params) => readClickHouse(tq, syntheticQuery(sql, params)));
  await runPullsSqlFixture(recording.read, checkRefresh);
  const rows = recording.recordings();
  await Bun.write(
    new URL("./recorded-sql.json", import.meta.url),
    `${JSON.stringify(rows, null, 2)}\n`
  );
  console.log(`${rows.length} synthetic ClickHouse responses recorded for the Pulls refresh.`);
}
