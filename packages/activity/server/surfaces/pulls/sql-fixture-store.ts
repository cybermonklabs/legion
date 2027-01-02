import type { Database } from "bun:sqlite";
import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { createHandler } from "../../http";
import {
  type Generation,
  type RefreshStep,
  type SurfacePreparation,
  surfacePreparation,
  type TimeRange,
} from "../../model";
import type { BoundParameters } from "../../sources/sql-workload";
import { createReader } from "../../sources/store";
import { replicaStatusRows, storeAnswer } from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import type { SurfaceModule } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";
import { githubReviewReader } from "./review-provenance";
import { migrations } from "./schema";
import { queries } from "./source";
import { pullsStep } from "./storage";

export type ReadSql = (sql: string, params: BoundParameters) => string | Promise<string>;
/** The store's answers for each named state of its rows. */
export type States = (state: string) => ReadSql;

export type Time = number;
/** The repository of the two-refresh fixture. */
export const fixtureRepo = "demo/pull-receipts";
/** The repository of the storage scenarios. */
export const repo = "example/widgets";

/** A time as GitHub writes it in a payload. */
export const iso = (time: Time) => new Date(time).toISOString().replace(".000Z", "Z");

interface CreditRow {
  issue: string;
  repo: string;
  number: number;
  merged: Time | null;
  closed: Time | null;
}
interface DeliveryRow {
  repo: string;
  number: number;
  kind: "pr" | "review" | "checks";
  action: string;
  key: string;
  received: Time;
  written: Time;
  payload: string;
}
export interface RunRow {
  repo: string;
  run: string;
  attempt: number;
  rank: number;
  status: string;
  conclusion: string;
  label: string;
  created: Time | null;
  started: Time | null;
  received: Time;
  written: Time;
  pulls: number[];
  event: string;
  head: string;
}
interface JobRow {
  repo: string;
  job: string;
  run: string;
  attempt: number;
  rank: number;
  status: string;
  conclusion: string;
  label: string;
  created: Time | null;
  started: Time | null;
  completed: Time | null;
  received: Time;
  written: Time;
}

/** Rows of the store relations the Pulls refresh reads, as the store keeps them. */
export interface StoreRows {
  credits: CreditRow[];
  deliveries: DeliveryRow[];
  runs: RunRow[];
  jobs: JobRow[];
}

interface Written {
  repo?: string;
  written?: Time;
}

export function credit(
  number: number,
  { issue = "DEMO-2", repo: name = repo, merged = null, closed = null }: Partial<CreditRow> = {}
): CreditRow {
  return { issue, repo: name, number, merged, closed };
}

/** A pull request delivery; the producer writes every payload value as a string. */
export function pullDelivery(
  number: number,
  received: Time,
  fields: Record<string, string> = {},
  {
    repo: name = repo,
    written = received + 500,
    updated = received - 1_000,
  }: Written & {
    updated?: Time;
  } = {}
): DeliveryRow {
  const action = fields.action ?? "edited";
  const payload = JSON.stringify({
    action,
    author: "fixture-author[bot]",
    base_ref: "main",
    draft: "false",
    head_sha: "a1b2c3",
    kind: "pr",
    merged: "false",
    number: String(number),
    repo: name,
    state: "open",
    title: "Example change",
    updated_at: iso(updated),
    url: `https://github.com/${name}/pull/${number}`,
    ...fields,
  });
  const key = `pr-${name}-${number}-${received}-${action}`;
  return { repo: name, number, kind: "pr", action, key, received, written, payload };
}

export function reviewDelivery(
  number: number,
  id: string,
  received: Time,
  state: string,
  {
    repo: name = repo,
    written = received + 500,
    submitted = received - 500,
    action = "submitted",
  }: Written & { submitted?: Time; action?: string } = {}
): DeliveryRow {
  const payload = JSON.stringify({
    action,
    author: "fixture-reviewer[bot]",
    commit_id: "a1b2c3",
    head_sha: "a1b2c3",
    kind: "review",
    number: String(number),
    parent_kind: "pr",
    repo: name,
    review_id: id,
    state,
    submitted_at: iso(submitted),
    title: "Example change",
  });
  const key = `review-${name}-${id}-${received}-${action}`;
  return { repo: name, number, kind: "review", action, key, received, written, payload };
}

/** A checks delivery. Check run IDs are JSON numbers, wider than a double holds exactly. */
export function checksDelivery(
  number: number,
  received: Time,
  runs: [id: string, name: string, conclusion: string][],
  { repo: name = repo, written = received + 500 }: Written = {}
): DeliveryRow {
  const listed = runs
    .map(([id, check, conclusion]) => {
      return `{"name":"${check}","id":${id},"conclusion":"${conclusion}","app_id":15368}`;
    })
    .join(",");
  const payload = `{"kind":"checks","repo":"${name}","number":"${number}","sha":"a1b2c3","check_runs":[${listed}],"generation":1}`;
  const key = `checks-${name}-${number}-${received}`;
  return { repo: name, number, kind: "checks", action: "", key, received, written, payload };
}

/** One delivered row of a workflow attempt; `rank` is the store's `action_rank`. */
export function runRow(
  run: string,
  received: Time,
  options: Pick<RunRow, "rank" | "status" | "pulls"> & Partial<RunRow>
): RunRow {
  return {
    repo,
    attempt: 1,
    conclusion: "",
    label: "Example workflow",
    created: null,
    started: null,
    written: received + 500,
    event: "pull_request",
    head: "a1b2c3",
    ...options,
    run,
    received,
  };
}

/** One delivered row of a workflow job; `rank` is the store's `action_rank`. */
export function jobRow(
  job: string,
  run: string,
  received: Time,
  options: Partial<JobRow> = {}
): JobRow {
  return {
    repo,
    attempt: 1,
    rank: 4,
    status: "completed",
    conclusion: "success",
    label: `Job ${job}`,
    created: null,
    started: null,
    completed: null,
    written: received + 500,
    ...options,
    job,
    run,
    received,
  };
}

const quote = (value: string) => `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
const stamp = (time: Time | null) =>
  time === null ? "NULL" : quote(new Date(time).toISOString().replace("T", " ").replace("Z", ""));
const utc = "DateTime64(3, \\'UTC\\')";

function relation(columns: string, rows: string[], empty: string) {
  if (rows.length === 0) return `(SELECT * FROM values('${columns}', ${empty}) WHERE 0)`;
  return `values('${columns}',\n    ${rows.join(",\n    ")})`;
}

const jobColumns = `repository String, job_id UInt64, run_id UInt64, run_attempt UInt32, name String, head_sha String, conclusion String, status String, started_at Nullable(${utc}), completed_at Nullable(${utc}), created_at Nullable(${utc}), received_at ${utc}, written_at ${utc}, action_rank UInt8, delivery_id String`;
const jobValues = (row: JobRow) =>
  `(${quote(row.repo)}, ${row.job}, ${row.run}, ${row.attempt}, ${quote(row.label)}, 'a1b2c3', '${row.conclusion}', '${row.status}', ${stamp(row.started)}, ${stamp(row.completed)}, ${stamp(row.created)}, ${stamp(row.received)}, ${stamp(row.written)}, ${row.rank}, 'job-${row.job}-${row.rank}-${row.received}')`;

/**
 * Statements that create the local MergeTree table `name` with the store's `events.ci_jobs`
 * primary key and per-part minimum and maximum statistics, and insert each of `parts` as one
 * part. Two-row granules span several runs, as the store's do.
 */
export function storeJobsTable(name: string, parts: JobRow[][]) {
  return [
    `CREATE TABLE ${name} (${jobColumns.replaceAll("\\'", "'")}) ENGINE = MergeTree
      ORDER BY (repository, run_id, run_attempt, job_id) SETTINGS index_granularity = 2`,
    `ALTER TABLE ${name} ADD STATISTICS job_id, run_id, run_attempt, received_at, written_at TYPE minmax`,
    ...parts.map(
      (rows) =>
        `INSERT INTO ${name} SELECT * FROM values('${jobColumns}', ${rows.map(jobValues).join(", ")})`
    ),
  ].join(";\n");
}

function relations(rows: StoreRows): Record<string, string> {
  return {
    "events.issue_pull_requests_public": relation(
      `project String, issue_key String, repo String, number UInt64, merged_at Nullable(${utc}), closed_at Nullable(${utc})`,
      rows.credits.map(
        (row) =>
          `('${row.issue.split("-")[0]}', '${row.issue}', ${quote(row.repo)}, ${row.number}, ${stamp(row.merged)}, ${stamp(row.closed)})`
      ),
      "('', '', '', 0, NULL, NULL)"
    ),
    "events.github_deliveries_public": relation(
      `repository String, number UInt64, kind String, action String, fact_key String, received_at ${utc}, written_at ${utc}, payload String`,
      rows.deliveries.map(
        (row) =>
          `(${quote(row.repo)}, ${row.number}, '${row.kind}', '${row.action}', ${quote(row.key)}, ${stamp(row.received)}, ${stamp(row.written)}, ${quote(row.payload)})`
      ),
      "('', 0, '', '', '', 0, 0, '')"
    ),
    "events.ci_runs_public": relation(
      `repository String, run_id UInt64, run_attempt UInt32, action_rank UInt8, delivery_id String, name String, head_sha String, event String, conclusion String, status String, run_started_at Nullable(${utc}), created_at Nullable(${utc}), received_at ${utc}, written_at ${utc}, pull_requests Array(UInt64)`,
      rows.runs.map(
        (row) =>
          `(${quote(row.repo)}, ${row.run}, ${row.attempt}, ${row.rank}, 'delivery-${row.run}-${row.attempt}-${row.rank}-${row.received}', ${quote(row.label)}, ${quote(row.head)}, ${quote(row.event)}, '${row.conclusion}', '${row.status}', ${stamp(row.started)}, ${stamp(row.created)}, ${stamp(row.received)}, ${stamp(row.written)}, [${row.pulls.join(",")}])`
      ),
      "('', 0, 0, 0, '', '', '', '', '', '', NULL, NULL, 0, 0, [])"
    ),
    "events.ci_jobs_public": relation(
      jobColumns,
      rows.jobs.map(jobValues),
      "('', 0, 0, 0, '', '', '', '', NULL, NULL, NULL, 0, 0, 0, '')"
    ),
  };
}

const emitted = new Set<string>([
  queries.credits,
  queries.newest,
  queries.newestListed,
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
 * The emitted SQL with each store relation replaced by the inline rows of `rows`, or by the
 * local table that `tables` names for it, and each parameter bound inline, refusing SQL that
 * could read any other relation.
 */
export function syntheticQuery(
  sql: string,
  params: BoundParameters,
  rows: StoreRows,
  tables: Readonly<Record<string, string>> = {}
) {
  assert(emitted.has(sql), "The Pulls recorder accepts only emitted Pulls source SQL.");
  const inlineRows = relations(rows);
  const inline = sql.replace(/\bevents\.\w+/g, (name) => {
    const values = tables[name] ?? inlineRows[name];
    assert(values, `No synthetic relation for ${name}`);
    return `(SELECT * FROM ${values})`;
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

/** A store answer that fails as ClickHouse fails a read, with its exception code. */
export class StoreRefusal extends Error {
  constructor(readonly code: string) {
    super(`Code: ${code}. DB::Exception: synthetic refusal`);
  }
}

function serveStore(read: () => ReadSql, lagging: () => boolean) {
  const headers = { "X-ClickHouse-Server-Display-Name": "pulls-fixture" };
  let failure: unknown;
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
        const text = sql.replaceAll("\r\n", "\n");
        if (text.includes("FROM events.activity_replica_status_v1")) throw new StoreRefusal("60");
        const body = text.includes("FROM system.replicas")
          ? replicaStatusRows(
              text,
              (name) => ({
                queue_size: name === "events.github_deliveries" && lagging() ? 1 : 0,
              }),
              [
                "events.github_deliveries",
                "events.ci_runs",
                "events.ci_jobs",
                "events.issue_timeline_rows",
                "events.project_visibility",
                "events.project_visibility_ranked",
              ]
            )
              .map((row) => JSON.stringify(row))
              .join("\n")
          : await read()(text, params);
        return storeAnswer(body, { headers });
      } catch (cause) {
        if (cause instanceof StoreRefusal)
          return new Response(cause.message, {
            status: cause.code === "60" ? 404 : 500,
            headers: { ...headers, "X-ClickHouse-Exception-Code": cause.code },
          });
        failure ??= cause;
        return new Response("Fixture SQL failed", { status: 500 });
      }
    },
  });
  return {
    store: createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href }),
    failure: () => failure,
    stop: () => server.stop(true),
  };
}

const fixtureTree: Record<string, string[]> = {
  "DEMO-2": ["DEMO-1"],
  "DEMO-3": ["DEMO-1"],
  "DEMO-4": [],
};

const coreSources = (tree: () => Record<string, string[]>): Sources => ({
  async *issues() {
    for (const [key, ancestors] of Object.entries(tree()))
      yield { key, project: "DEMO", title: null, status: null, ancestors };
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
});

/**
 * One publish: the cut and the state of the store's rows. With `pullsFails` the Pulls step fails,
 * so the core publishes the generation without its write; without it, a publish that does not keep
 * the Pulls write fails with the surface's reason. With `readSeconds` the step's clock moves on by
 * that many seconds at each read of listed pull requests, against the core's budget. `tree` gives
 * the core's issue tree for the publish (each issue's ancestors), else the scenarios' tree. After
 * the publish the writer fills history in its wait until the fill is complete; `history: false`
 * skips that wait, and a number gives the wait that many milliseconds.
 */
export interface Step {
  state: string;
  cut: TimeRange;
  pullsFails?: boolean;
  readSeconds?: number;
  tree?: Record<string, string[]>;
  history?: false | number;
  replicaLagging?: boolean;
}

/** A read model writer of the real core with the Pulls refresh as its one surface. */
export interface PullsWriter {
  db: Database;
  /** The refresh error the read model records. */
  failure(): string | null;
  /** The Pulls surface's last good preparation, as the core keeps it. */
  kept(): SurfacePreparation | null;
  fetch(request: Request): Promise<Response>;
  /** Publish at the step's cut, reading the store's answers for the step's state. */
  publish(step: Step): Promise<Generation>;
  /** The writer's wait of `ms` after the last publish, in which history parts load. */
  wait(ms: number): Promise<void>;
  /** The number of loaded pull requests after each kept Pulls write, history parts included. */
  loads(): number[];
  close(): Promise<void>;
}

type FixtureOptions = {
  pullsPerRead?: number;
  historyPulls?: number;
  historyUnits?: number;
  githubReview?: (url: string, options: RequestInit) => Promise<Response>;
  reviewObservedAt?: () => number;
};

const historyWaitMs = 120_000;

export function pullsWriter(
  states: States,
  routes: SurfaceModule["routes"] = () => [],
  { pullsPerRead, historyPulls, historyUnits, githubReview, reviewObservedAt }: FixtureOptions = {}
): PullsWriter {
  let read: ReadSql | undefined;
  let current: Step | undefined;
  let advance = 0;
  const served = serveStore(
    () => {
      assert(read && current);
      const answer = read;
      const seconds = current.readSeconds ?? 0;
      return (sql, params) => {
        if (sql === queries.listed.github) advance += seconds * 1_000;
        return answer(sql, params);
      };
    },
    () => current?.replicaLagging === true
  );
  const step = pullsStep(served.store, {
    pullsPerRead,
    historyPulls,
    historyUnits,
    now: () => Date.now() + advance,
    readReview: githubReview
      ? githubReviewReader(async () => "fixture-token", githubReview, reviewObservedAt)
      : undefined,
  });
  const pulls: RefreshStep = {
    surface: step.surface,
    async prepare(cut, signal, context) {
      assert(current);
      if (current.pullsFails) throw new Error("The Pulls step failed.");
      return step.prepare(cut, signal, context);
    },
    prepareHistory: (cut, signal, context) =>
      step.prepareHistory?.(cut, signal, context) ?? Promise.resolve(null),
    published() {
      const { loaded } = model.db
        .query<{ loaded: number }, []>("SELECT count(*) AS loaded FROM pulls_load")
        .get() ?? { loaded: 0 };
      loads.push(loaded);
    },
  };
  const loads: number[] = [];
  const registry = registerSurfaces([{ routes, migrations, refresh: () => [pulls] }], served.store);
  const directory = mkdtempSync(join(memoryRoot({ need: 4 * 1024 * 1024 }), "pulls-fixture-"));
  const model = registry.openWriter(join(directory, "activity.sqlite"));
  const wait = async (ms: number) => {
    advance = 0;
    await model.fillHistory(Date.now() + ms, new AbortController().signal);
    const failure = served.failure();
    if (failure) throw failure;
  };
  return {
    db: model.db,
    failure: () => model.failure(),
    kept: () => surfacePreparation(model.db, step.surface),
    fetch: createHandler(registry.routes({ model, sources: coreSources(() => fixtureTree) })),
    async publish(next: Step): Promise<Generation> {
      read = states(next.state);
      current = next;
      advance = 0;
      let generation: Generation;
      try {
        generation = await model.refresh(
          coreSources(() => next.tree ?? fixtureTree),
          { ...next.cut, observedAt: next.cut.observedAt ?? next.cut.to },
          AbortSignal.timeout(120_000)
        );
      } catch (cause) {
        throw served.failure() ?? cause;
      }
      const failure = served.failure();
      if (failure) throw failure;
      const preparation = surfacePreparation(model.db, step.surface);
      if (!next.pullsFails && preparation?.generation !== generation.id)
        throw new Error(`The Pulls surface was not kept: ${preparation?.reason ?? "no reason"}`);
      if (next.history !== false) {
        await wait(next.history ?? historyWaitMs);
        if (next.history === undefined && surfacePreparation(model.db, step.surface)?.completeFrom)
          throw new Error("The Pulls history fill did not complete in the wait.");
      }
      return generation;
    },
    wait,
    loads: () => [...loads],
    async close() {
      model.close();
      await served.stop();
      rmSync(directory, { recursive: true, force: true });
    },
  };
}

/**
 * The rows of each table the Pulls surface owns, sorted, to compare two read models; all but
 * `pulls_cut`, which holds the generation's own ID and capture time, and `pulls_load`, which holds
 * the window start of each pull request's load. The newest scope comparison ignores history
 * revision because partitioning may publish the same values in a different number of parts.
 */
export function pullsTables(db: Database) {
  const tables = db
    .query<{ name: string }, []>(
      "SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'pulls\\_%' ESCAPE '\\' AND name NOT IN ('pulls_cut', 'pulls_load') ORDER BY name"
    )
    .all()
    .map(({ name }) => name);
  assert(tables.length > 0, "The read model has no Pulls tables.");
  return Object.fromEntries(
    tables.map((table) => [
      table,
      db
        .query(
          table === "pulls_newest_cut"
            ? `SELECT singleton, observed_at, includes_checked_jobs, eligibility_version,
                window_from, window_to FROM pulls_newest_cut`
            : `SELECT * FROM ${table}`
        )
        .all()
        .map((row) => JSON.stringify(row))
        .sort(),
    ])
  );
}

/** Publish each step in a new writer and give the writer and each step's kept preparation to `use`. */
export async function publishSteps<T>(
  states: States,
  steps: readonly Step[],
  use: (writer: PullsWriter, kept: (SurfacePreparation | null)[]) => T | Promise<T>,
  options: FixtureOptions = {}
) {
  const writer = pullsWriter(states, undefined, options);
  try {
    const kept: (SurfacePreparation | null)[] = [];
    for (const step of steps) {
      await writer.publish(step);
      kept.push(writer.kept());
    }
    return await use(writer, kept);
  } finally {
    await writer.close();
  }
}
