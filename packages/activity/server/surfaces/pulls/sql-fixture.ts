import type { Database } from "bun:sqlite";
import assert from "node:assert/strict";
import { createHandler } from "../../http";
import {
  type Generation,
  type RefreshStep,
  type SurfacePreparation,
  surfacePreparation,
  type TimeRange,
} from "../../model";
import {
  type BoundParameters,
  type Recording,
  recordSql,
  replaySql,
} from "../../sources/sql-workload";
import { createReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import type { SurfaceModule } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";
import { pullsDetailSchema, pullsListSchema } from "./contract";
import { migrations } from "./schema";
import { queries } from "./source";
import { pullsStep } from "./storage";

type ReadSql = (sql: string, params: BoundParameters) => string | Promise<string>;
/** The store's answers for each named state of its rows. */
export type States = (state: string) => ReadSql;

type Time = number;
const fixtureRepo = "demo/pull-receipts";
/** The repository of the storage scenarios. */
export const repo = "example/widgets";

const iso = (time: Time) => new Date(time).toISOString().replace(".000Z", "Z");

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
interface RunRow {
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
      `repository String, job_id UInt64, run_id UInt64, run_attempt UInt32, name String, head_sha String, conclusion String, status String, started_at Nullable(${utc}), completed_at Nullable(${utc}), created_at Nullable(${utc}), received_at ${utc}, written_at ${utc}, action_rank UInt8, delivery_id String`,
      rows.jobs.map(
        (row) =>
          `(${quote(row.repo)}, ${row.job}, ${row.run}, ${row.attempt}, ${quote(row.label)}, 'a1b2c3', '${row.conclusion}', '${row.status}', ${stamp(row.started)}, ${stamp(row.completed)}, ${stamp(row.created)}, ${stamp(row.received)}, ${stamp(row.written)}, ${row.rank}, 'job-${row.job}-${row.rank}-${row.received}')`
      ),
      "('', 0, 0, 0, '', '', '', '', NULL, NULL, NULL, 0, 0, 0, '')"
    ),
  };
}

const emitted = new Set<string>([
  queries.credits,
  queries.newest,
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
 * The emitted SQL with each store relation replaced by the inline rows of `rows` and each
 * parameter bound inline, refusing SQL that could read any other relation.
 */
export function syntheticQuery(sql: string, params: BoundParameters, rows: StoreRows) {
  assert(emitted.has(sql), "The Pulls recorder accepts only emitted Pulls source SQL.");
  const inlineRows = relations(rows);
  const inline = sql.replace(/\bevents\.\w+/g, (name) => {
    const values = inlineRows[name];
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

function serveStore(read: () => ReadSql) {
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
        return new Response(await read()(sql.replaceAll("\r\n", "\n"), params));
      } catch (cause) {
        if (cause instanceof StoreRefusal)
          return new Response(cause.message, {
            status: 500,
            headers: { "X-ClickHouse-Exception-Code": cause.code },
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
 * the core's issue tree for the publish (each issue's ancestors), else the scenarios' tree.
 */
export interface Step {
  state: string;
  cut: TimeRange;
  pullsFails?: boolean;
  readSeconds?: number;
  tree?: Record<string, string[]>;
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
  close(): Promise<void>;
}

export function pullsWriter(
  states: States,
  routes: SurfaceModule["routes"] = () => [],
  { pullsPerRead }: { pullsPerRead?: number } = {}
): PullsWriter {
  let read: ReadSql | undefined;
  let current: Step | undefined;
  let advance = 0;
  const served = serveStore(() => {
    assert(read && current);
    const answer = read;
    const seconds = current.readSeconds ?? 0;
    return (sql, params) => {
      if (sql === queries.listed.github) advance += seconds * 1_000;
      return answer(sql, params);
    };
  });
  const step = pullsStep(served.store, { pullsPerRead, now: () => Date.now() + advance });
  const pulls: RefreshStep = {
    surface: step.surface,
    async prepare(cut, signal, context) {
      assert(current);
      if (current.pullsFails) throw new Error("The Pulls step failed.");
      return step.prepare(cut, signal, context);
    },
  };
  const registry = registerSurfaces([{ routes, migrations, refresh: () => [pulls] }], served.store);
  const model = registry.openWriter(":memory:");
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
      return generation;
    },
    async close() {
      model.close();
      await served.stop();
    },
  };
}

/**
 * The rows of each table the Pulls surface owns, sorted, to compare two read models; all but
 * `pulls_cut`, which holds the generation's own ID and capture time, and `pulls_load`, which holds
 * the window start of each pull request's load.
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
        .query(`SELECT * FROM ${table}`)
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
  options: { pullsPerRead?: number } = {}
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

const start = Date.parse("2026-12-20T00:00:00.000Z");
/** A time of the storage scenarios, in minutes after their start. */
export const at = (minutes: number) => start + minutes * 60_000;

function history(): StoreRows {
  const rows: StoreRows = { credits: [], deliveries: [], runs: [], jobs: [] };
  for (let number = 10; number < 22; number++) {
    rows.credits.push(credit(number, number === 11 ? { merged: at(50) } : {}));
    rows.deliveries.push(
      pullDelivery(number, at(number), number % 3 === 0 ? { draft: "true" } : {}),
      reviewDelivery(
        number,
        `${5000 + number}`,
        at(30 + number),
        number % 2 ? "approved" : "changes_requested"
      ),
      checksDelivery(number, at(41 + number), [[`${7000 + number}`, `job ${7000 + number}`, ""]])
    );
    const run = `${100 + number}`;
    rows.runs.push(
      runRow(run, at(40 + number), { rank: 1, status: "queued", pulls: [number], created: at(39) }),
      runRow(run, at(42 + number), {
        rank: 3,
        status: "completed",
        conclusion: "success",
        pulls: [number],
        created: at(39),
        started: at(40 + number),
      })
    );
    rows.jobs.push(jobRow(`${7000 + number}`, run, at(43 + number), { started: at(42 + number) }));
  }
  rows.deliveries.push(
    pullDelivery(12, at(-120), {}, { updated: at(-121) }),
    reviewDelivery(12, "6012", at(-100), "approved"),
    pullDelivery(25, at(100)),
    checksDelivery(25, at(31), [["7025", "job 7025", ""]]),
    checksDelivery(15, at(31), [["7215", "job 7215", ""]]),
    pullDelivery(13, at(5), { action: "enqueued" }),
    pullDelivery(13, at(8), { action: "dequeued", reason: "CI_FAILURE" }, { updated: at(4) }),
    pullDelivery(14, at(-100), { action: "enqueued" }),
    pullDelivery(14, at(-95), { action: "dequeued", reason: "MERGE_CONFLICT" }),
    pullDelivery(14, at(-90))
  );
  rows.credits.push(credit(25), credit(26), credit(27));
  rows.deliveries.push(
    pullDelivery(26, at(-55)),
    reviewDelivery(26, "6026", at(-50), "approved"),
    pullDelivery(27, at(-90))
  );
  rows.runs.push(
    runRow("125", at(30), { rank: 2, status: "in_progress", pulls: [25], created: at(29) }),
    runRow("125", at(32), {
      rank: 3,
      status: "completed",
      conclusion: "success",
      pulls: [25],
      created: at(29),
    }),
    runRow("132", at(100), { rank: 2, status: "in_progress", pulls: [18], created: at(99) }),
    runRow("133", at(101), { rank: 2, status: "in_progress", pulls: [19], created: at(99) })
  );
  rows.jobs.push(
    jobRow("7025", "125", at(33), { created: at(30) }),
    jobRow("7112", "112", at(56), { conclusion: "failure", created: at(52) })
  );
  return rows;
}

function changed(change: (rows: StoreRows) => void) {
  const rows = history();
  change(rows);
  return rows;
}

function headHistory(): StoreRows {
  const rows = history();
  rows.credits.push(credit(40));
  rows.deliveries.push(pullDelivery(40, at(-55), { action: "opened", head_sha: "h40" }));
  rows.runs.push(
    runRow("140", at(-48), {
      rank: 3,
      status: "completed",
      conclusion: "success",
      pulls: [],
      head: "h40",
      created: at(-50),
      started: at(-49),
    })
  );
  rows.jobs.push(jobRow("7140", "140", at(-47), { created: at(-49) }));
  return rows;
}

function headChanged(change: (rows: StoreRows) => void) {
  const rows = headHistory();
  change(rows);
  return rows;
}

function headRuns(): StoreRows {
  const completed = (run: string, head: string, created: Time, rest: Partial<RunRow> = {}) =>
    runRow(run, created + 2 * 60_000, {
      rank: 3,
      status: "completed",
      conclusion: "success",
      pulls: [],
      head,
      created,
      started: created + 60_000,
      ...rest,
    });
  return {
    credits: [credit(60), credit(61), credit(62), credit(63), credit(64)],
    deliveries: [
      pullDelivery(60, at(6), { action: "opened", head_sha: "h60" }),
      pullDelivery(61, at(6), { action: "synchronize", head_sha: "h61" }),
      pullDelivery(62, at(7), { action: "reopened", head_sha: "h61" }),
      pullDelivery(63, at(26), { action: "synchronize", head_sha: "h63" }),
      pullDelivery(64, at(15), { action: "opened", head_sha: "h64" }, { updated: at(9) }),
    ],
    runs: [
      completed("900", "h60", at(10)),
      completed("901", "h61", at(10)),
      completed("902", "h60", at(10), { event: "push" }),
      completed("903", "h63", at(20)),
      completed("904", "h64", at(10)),
    ],
    jobs: [
      jobRow("9900", "900", at(13), { created: at(11) }),
      jobRow("9901", "901", at(13), { created: at(11) }),
      jobRow("9902", "902", at(13), { created: at(11) }),
      jobRow("9903", "903", at(23), { created: at(21) }),
      jobRow("9904", "904", at(13), { created: at(11) }),
    ],
  };
}

function merged(rows: StoreRows) {
  const newest = <T extends { rank: number; received: Time }>(
    all: T[],
    key: (row: T) => string
  ) => {
    const kept = new Map<string, T>();
    for (const row of all) {
      const previous = kept.get(key(row));
      const newer =
        !previous ||
        row.rank > previous.rank ||
        (row.rank === previous.rank && row.received > previous.received);
      if (newer) kept.set(key(row), row);
    }
    return [...kept.values()];
  };
  rows.runs = newest(rows.runs, (row) => `${row.repo}#${row.run}:${row.attempt}`);
  rows.jobs = newest(rows.jobs, (row) => `${row.repo}#${row.job}`);
}

/** The cut of the first refresh of each incremental case. */
export const historyCut: TimeRange = { from: at(-60), to: at(120) };
const next: TimeRange = { from: at(-60), to: at(125) };
const oneRefresh: TimeRange = { from: at(0), to: at(60) };

/**
 * The store rows of each state the storage scenarios read. A state's name says how it differs
 * from `history`, the state the first refresh of each incremental case reads.
 */
export const storageStates: Record<string, () => StoreRows> = {
  snapshots: () => ({
    credits: [credit(1), credit(2)],
    deliveries: [
      pullDelivery(1, at(10), { draft: "true", title: "Add Ünïcode Title" }),
      pullDelivery(1, at(20), { merged: "true", state: "closed", title: "Add Ünïcode Title" }),
      pullDelivery(2, at(15), { draft: "true", title: "" }),
    ],
    runs: [],
    jobs: [],
  }),
  census: () => ({
    credits: [credit(3, { merged: at(30) }), credit(4, { closed: at(30) })],
    deliveries: [
      pullDelivery(3, at(31), { state: "closed" }, { updated: at(30) }),
      pullDelivery(4, at(31), { state: "closed" }, { updated: at(30) }),
      pullDelivery(4, at(41), {}, { updated: at(40) }),
    ],
    runs: [],
    jobs: [],
  }),
  workflow: () => ({
    credits: [credit(5), credit(6), credit(8)],
    deliveries: [],
    runs: [
      runRow("700", at(10), { rank: 1, status: "queued", pulls: [5], created: at(9) }),
      runRow("700", at(12), {
        rank: 2,
        status: "in_progress",
        pulls: [5],
        created: at(9),
        started: at(11),
      }),
      runRow("700", at(14), {
        rank: 3,
        status: "completed",
        conclusion: "success",
        pulls: [5],
        created: at(9),
        started: at(11),
      }),
      runRow("701", at(20), { rank: 1, status: "queued", pulls: [5], created: at(19) }),
      runRow("702", at(30), {
        attempt: 2,
        rank: 3,
        status: "completed",
        conclusion: "failure",
        pulls: [6],
        created: at(1),
        started: at(25),
      }),
      runRow("703", at(31), { rank: 2, status: "in_progress", pulls: [6] }),
      runRow("704", at(40), {
        rank: 3,
        status: "completed",
        conclusion: "success",
        pulls: [8],
        created: at(38),
      }),
      runRow("704", at(45), { rank: 1, status: "requested", pulls: [8], created: at(38) }),
    ],
    jobs: [
      jobRow("9101", "700", at(13), { created: at(10), started: at(11) }),
      jobRow("9102", "701", at(21), {
        rank: 1,
        status: "queued",
        conclusion: "",
        created: at(20),
      }),
    ],
  }),
  links: () => ({
    credits: [credit(6), credit(7)],
    deliveries: [
      checksDelivery(6, at(12), [["9002", "job 9002", "failure"]]),
      checksDelivery(7, at(13), [["9003", "job 9003", "success"]]),
      checksDelivery(6, at(14), [["9005", "job 9005", ""]]),
    ],
    runs: [
      runRow("800", at(10), { rank: 2, status: "in_progress", pulls: [6], created: at(9) }),
      runRow("801", at(10), { rank: 2, status: "in_progress", pulls: [] }),
      runRow("802", at(10), { rank: 2, status: "in_progress", pulls: [] }),
    ],
    jobs: [
      jobRow("9001", "800", at(11), { started: at(10) }),
      jobRow("9002", "801", at(15), { conclusion: "failure", created: at(11) }),
      jobRow("9003", "802", at(16), { completed: at(15) }),
      jobRow("9004", "802", at(16)),
    ],
  }),
  queue: () => ({
    credits: [credit(50)],
    deliveries: [
      pullDelivery(50, at(-40), { action: "enqueued", head_sha: "h0" }),
      pullDelivery(50, at(-30), { action: "dequeued", reason: "CI_FAILURE", head_sha: "h0" }),
      pullDelivery(50, at(-20), { head_sha: "h1" }),
      pullDelivery(50, at(10), { action: "enqueued", head_sha: "h1" }),
      pullDelivery(50, at(20), {
        action: "auto_merge_disabled",
        reason: "Manually disabled by user",
        head_sha: "h2",
      }),
    ],
    runs: [],
    jobs: [],
  }),
  history,
  "new receipt": () =>
    changed((rows) => {
      rows.jobs.push(jobRow("7099", "113", at(122), { conclusion: "failure", created: at(121) }));
      rows.deliveries.push(pullDelivery(14, at(123), { state: "closed" }));
    }),
  "fifteen new credits": () =>
    changed((rows) => {
      for (let number = 40; number < 55; number++) {
        rows.credits.push(credit(number));
        rows.deliveries.push(pullDelivery(number, at(110)));
      }
      rows.deliveries.push(reviewDelivery(21, "8121", at(108), "commented"));
    }),
  "every pull reviewed again": () =>
    changed((rows) => {
      for (const { number } of rows.credits)
        rows.deliveries.push(reviewDelivery(number, `${8000 + number}`, at(122), "commented"));
    }),
  "receipt lost to replica lag": () =>
    changed((rows) => {
      rows.deliveries.push(reviewDelivery(21, "6021", at(60), "approved", { written: at(61) }));
    }),
  "late job of a listed check": () =>
    changed((rows) => {
      rows.jobs.push(jobRow("7215", "215", at(122), { created: at(30) }));
    }),
  "new checks delivery": () =>
    changed((rows) => {
      rows.deliveries.push(checksDelivery(16, at(122), [["7999", "job 7999", "failure"]]));
    }),
  "late receipt": () =>
    changed((rows) => {
      rows.deliveries.push(
        reviewDelivery(15, "6015", at(100), "changes_requested", { written: at(124) })
      );
    }),
  "first credit": () =>
    changed((rows) => {
      rows.credits.push(credit(30));
      rows.deliveries.push(pullDelivery(30, at(20)));
      rows.runs.push(
        runRow("130", at(21), { rank: 3, status: "completed", conclusion: "success", pulls: [30] })
      );
    }),
  "new run links two": () =>
    changed((rows) => {
      rows.runs.push(
        runRow("131", at(110), {
          rank: 3,
          status: "completed",
          conclusion: "success",
          pulls: [10, 11],
          written: at(124),
        })
      );
    }),
  "lost credit": () =>
    changed((rows) => {
      rows.credits = rows.credits.filter((row) => row.number !== 16);
    }),
  "census merge": () =>
    changed((rows) => {
      for (const row of rows.credits) if (row.number === 17) row.merged = at(124);
    }),
  "queue receipt": () =>
    changed((rows) => {
      rows.deliveries.push(
        pullDelivery(
          15,
          at(122),
          { action: "dequeued", reason: "MERGE_CONFLICT" },
          { updated: at(110) }
        )
      );
    }),
  "store merge": () =>
    changed((rows) => {
      rows.runs.push(
        runRow("132", at(121), {
          rank: 3,
          status: "completed",
          conclusion: "success",
          pulls: [18],
          created: at(99),
        })
      );
      merged(rows);
    }),
  "merge drops a link": () =>
    changed((rows) => {
      rows.runs.push(
        runRow("133", at(121), {
          rank: 3,
          status: "completed",
          conclusion: "success",
          pulls: [],
          created: at(99),
        })
      );
      merged(rows);
    }),
  "late write in the overlap": () =>
    changed((rows) => {
      rows.deliveries.push(reviewDelivery(20, "6020", at(118), "approved", { written: at(119) }));
    }),
  heads: headRuns,
  "head link": headHistory,
  "second head": () =>
    headChanged((rows) => {
      rows.deliveries.push(
        pullDelivery(
          41,
          at(-45),
          { action: "synchronize", head_sha: "h40" },
          { updated: at(-51), written: at(121) }
        )
      );
    }),
  "run linked by its head": () =>
    headChanged((rows) => {
      rows.runs.push(
        runRow("141", at(-30), {
          rank: 3,
          status: "completed",
          conclusion: "success",
          pulls: [],
          head: "h40",
          created: at(-35),
          started: at(-34),
          written: at(121),
        })
      );
    }),
};

/**
 * The second cut and state of each incremental case; its first refresh reads the state `first`,
 * else `history`.
 */
export const incrementalCases: Record<string, { state: string; cut: TimeRange; first?: string }> = {
  "a new receipt on one pull request": { state: "new receipt", cut: next },
  "a checks delivery": { state: "new checks delivery", cut: next },
  "the job of a check listed long before arriving": {
    state: "late job of a listed check",
    cut: next,
  },
  "a receipt written since the last refresh with an earlier receipt time": {
    state: "late receipt",
    cut: next,
  },
  "a receipt written in the overlap before the last observation": {
    state: "late write in the overlap",
    cut: next,
  },
  "a pull request with earlier receipts gaining its first credit": {
    state: "first credit",
    cut: next,
  },
  "a new run linking two pull requests": { state: "new run links two", cut: next },
  "a pull request losing its credit": { state: "lost credit", cut: next },
  "the census recording a merge": { state: "census merge", cut: next },
  "the window start moving past a pull request's receipts": {
    state: "history",
    cut: { from: at(45), to: at(126) },
  },
  "the window start moving past a pull request's workflow receipts only": {
    state: "history",
    cut: { from: at(34), to: at(126) },
  },
  "a queue receipt": { state: "queue receipt", cut: next },
  "the window start moving past a pull request's queue receipts": {
    state: "history",
    cut: { from: at(9), to: at(126) },
  },
  "the store merging workflow rows into each attempt's and job's newest": {
    state: "store merge",
    cut: next,
  },
  "a merge dropping an attempt's pull request link": { state: "merge drops a link", cut: next },
  "a second pull request's head record, written after the refresh that linked the attempt by its head":
    { first: "head link", state: "second head", cut: next },
  "a new attempt linked by a head recorded before it": {
    first: "head link",
    state: "run linked by its head",
    cut: next,
  },
};

/** The incremental refresh of an incremental case, and a full refresh at its second cut. */
export function incrementalSteps(name: string) {
  const change = incrementalCases[name];
  assert(change, `No incremental case ${name}`);
  const { first = "history", ...step } = change;
  return {
    incremental: [{ state: first, cut: historyCut }, step],
    full: [step],
  };
}

/** The most pull requests one read lists in the sequences whose reads do not all fit one budget. */
export const fillPullsPerRead = 5;

/** The steps of each scenario with a single sequence of publishes. */
export const storageSequences = {
  snapshots: [{ state: "snapshots", cut: oneRefresh }],
  census: [{ state: "census", cut: oneRefresh }],
  workflow: [{ state: "workflow", cut: oneRefresh }],
  links: [{ state: "links", cut: oneRefresh }],
  queue: [{ state: "queue", cut: oneRefresh }],
  heads: [{ state: "heads", cut: oneRefresh }],
  "a failed refresh": [
    { state: "history", cut: historyCut },
    { state: "new receipt", cut: { ...historyCut, to: at(140) }, pullsFails: true },
    { state: "new receipt", cut: { ...historyCut, to: at(160) } },
  ],
  "a change lost to replica lag": [
    { state: "history", cut: historyCut },
    { state: "receipt lost to replica lag", cut: { ...historyCut, to: at(140) } },
  ],
  "a fill over two refreshes": [
    { state: "history", cut: historyCut, readSeconds: 20 },
    { state: "history", cut: historyCut, readSeconds: 20 },
  ],
  "new credits beyond one budget": [
    { state: "history", cut: historyCut },
    { state: "fifteen new credits", cut: { ...historyCut, to: at(125) }, readSeconds: 20 },
  ],
  "more changes than one budget": [
    { state: "history", cut: historyCut },
    { state: "every pull reviewed again", cut: { ...historyCut, to: at(125) }, readSeconds: 20 },
    { state: "every pull reviewed again", cut: { ...historyCut, to: at(126) } },
  ],
} satisfies Record<string, Step[]>;

/** The last step of each full-refresh sequence alone, published into an empty read model. */
export function freshSteps(name: keyof typeof storageSequences): Step[] {
  const steps: Step[] = storageSequences[name];
  const last = steps.at(-1);
  assert(last);
  return [{ state: last.state, cut: last.cut }];
}

const clock = (time: string, date = "2026-12-23") => Date.parse(`${date}T${time}Z`);
const fixtureCuts = {
  first: { from: clock("00:00:00.000"), to: clock("21:00:00.000") },
  second: { from: clock("00:00:00.000"), to: clock("21:03:41.187") },
};
const run = "9007199254740993";
const runJob = "9007199254740994";
const checkJob = "9007199254740995";
const checkRun = "9007199254740996";
const otherPullJob = "9007199254741001";
const onFixture = { repo: fixtureRepo };
const fixtureRun = (id: string, rank: number, received: Time, rest: Partial<RunRow>) =>
  runRow(id, received, {
    ...onFixture,
    rank,
    status: "completed",
    pulls: [],
    created: clock("16:10:16.400"),
    started: clock("16:10:16.400"),
    ...rest,
  });

function fixtureRows(): StoreRows {
  const day22 = (time: string) => clock(time, "2026-12-22");
  const pull = (number: number, received: Time, fields: Record<string, string>, updated: Time) =>
    pullDelivery(number, received, fields, { ...onFixture, updated });
  const review = (
    number: number,
    id: string,
    received: Time,
    state: string,
    submitted: Time,
    action = "submitted"
  ) => reviewDelivery(number, id, received, state, { ...onFixture, submitted, action });
  const draft = { draft: "true" };
  return {
    credits: [
      credit(7, onFixture),
      credit(8, { ...onFixture, merged: clock("15:00:00.000") }),
      credit(10, { ...onFixture, issue: "DEMO-3" }),
      credit(11, { ...onFixture, issue: "DEMO-3" }),
      ...Array.from({ length: 51 }, (_, index) =>
        credit(200 + index, { ...onFixture, issue: "DEMO-4" })
      ),
    ],
    deliveries: [
      pull(7, day22("22:00:00.000"), { ...draft, action: "opened" }, day22("22:00:00.000")),
      pull(7, day22("23:00:00.000"), draft, day22("23:00:00.000")),
      pull(7, day22("22:10:00.000"), { ...draft, action: "enqueued" }, day22("22:10:00.000")),
      pull(
        7,
        day22("22:30:00.000"),
        { ...draft, action: "auto_merge_enabled" },
        day22("22:30:00.000")
      ),
      pull(7, clock("16:20:00.000"), { ...draft, action: "enqueued" }, clock("16:20:00.000")),
      pull(
        7,
        clock("21:01:00.000"),
        { ...draft, action: "dequeued", head_sha: "d4e5f6", reason: "CI_FAILURE" },
        clock("16:20:00.000")
      ),
      pull(7, clock("16:10:10.000"), draft, clock("16:10:09.000")),
      review(7, "104", day22("20:00:01.000"), "changes_requested", day22("20:00:00.000")),
      review(7, "104", day22("21:00:00.000"), "dismissed", day22("20:00:00.000"), "dismissed"),
      review(7, "102", clock("16:10:19.827"), "approved", clock("16:10:15.000")),
      review(7, "102", clock("17:00:00.000"), "approved", clock("16:10:15.000"), "edited"),
      review(7, "105", clock("16:30:01.000"), "commented", clock("16:30:00.000")),
      review(7, "103", clock("21:30:00.000"), "changes_requested", clock("21:29:59.000")),
      checksDelivery(
        7,
        clock("16:10:19.827"),
        [
          [checkJob, "Example job", "failure"],
          ["555", "Other repository job", "failure"],
        ],
        onFixture
      ),
      checksDelivery(
        7,
        clock("16:10:30.000"),
        [
          [checkJob, "Example job", "failure"],
          ["555", "Other repository job", "success"],
        ],
        onFixture
      ),
      pull(8, clock("15:00:01.000"), { action: "closed", state: "closed" }, clock("15:00:00.000")),
      checksDelivery(
        10,
        clock("16:11:00.000"),
        [[otherPullJob, "Other pull job", "success"]],
        onFixture
      ),
      review(10, "110", clock("21:02:00.000"), "changes_requested", clock("21:01:59.000")),
      review(10, "110", clock("21:03:00.000"), "dismissed", clock("21:01:59.000"), "dismissed"),
      pullDelivery(
        11,
        clock("14:00:01.000"),
        { action: "closed", merged: "true", state: "closed" },
        { repo: "Demo/Pull-Receipts", updated: clock("14:00:00.000") }
      ),
      pull(99, clock("16:00:00.000"), { action: "opened" }, clock("16:00:00.000")),
    ],
    runs: [
      fixtureRun(run, 1, clock("16:10:16.500"), {
        status: "queued",
        pulls: [7],
        written: clock("16:10:17.000"),
      }),
      fixtureRun(run, 2, clock("16:10:18.000"), {
        status: "in_progress",
        pulls: [7],
        written: clock("16:10:18.500"),
      }),
      fixtureRun(run, 3, clock("16:10:20.000"), {
        conclusion: "failure",
        pulls: [7],
        written: clock("16:10:20.500"),
      }),
      fixtureRun("9007199254740997", 3, clock("16:10:22.000"), {
        conclusion: "success",
        label: "Same head without a link",
        event: "push",
        written: clock("16:10:22.500"),
      }),
      fixtureRun(checkRun, 3, clock("16:10:21.000"), {
        conclusion: "failure",
        label: "Merge queue",
        event: "merge_group",
        written: clock("16:10:21.500"),
      }),
    ],
    jobs: [
      jobRow(runJob, run, clock("16:10:19.000"), {
        ...onFixture,
        label: "Linked job",
        started: clock("16:10:18.700"),
        written: clock("16:10:19.500"),
      }),
      jobRow(checkJob, checkRun, clock("16:10:21.000"), {
        ...onFixture,
        label: "Example job",
        conclusion: "failure",
        started: clock("16:10:20.900"),
        written: clock("21:01:00.000"),
      }),
      jobRow("9007199254740999", "9007199254740997", clock("16:10:23.000"), {
        ...onFixture,
        label: "Unlinked job",
        started: clock("16:10:22.900"),
        written: clock("16:10:23.500"),
      }),
      jobRow(otherPullJob, "9007199254741002", clock("16:12:00.000"), {
        ...onFixture,
        label: "Other pull job",
        started: clock("16:11:59.000"),
        written: clock("16:12:00.500"),
      }),
      jobRow("555", "556", clock("16:10:24.000"), {
        repo: "demo/other-repo",
        label: "Other repository job",
        conclusion: "failure",
        started: clock("16:10:23.900"),
        written: clock("16:10:24.500"),
      }),
    ],
  };
}

const fixtureState = "fixture";

export interface PullsFixture {
  db: Database;
  generation: string;
  /** The pull requests the second, incremental refresh read from the store. */
  listed: number[];
  fetch: (request: Request) => Promise<Response>;
}

/**
 * Serve `read` as the store, publish a full refresh and then an incremental one through the real
 * reader and writer, and give the published read model to `use`. The fixture's store rows hold a
 * negative case for each exact join: a run of the same head without a pull request link, a job
 * whose ID another repository's check lists, a check whose job belongs to another pull request, a
 * review received after the cutoff, an uncredited pull request and a repository name in mixed
 * case; and workflow rows not yet merged into their newest, a commented, an edited and a dismissed
 * review, and a dismissal received before the window.
 */
export async function runPullsSqlFixture<T>(
  read: ReadSql,
  use: (fixture: PullsFixture) => T | Promise<T>,
  routes: SurfaceModule["routes"] = () => []
) {
  const listed = new Set<number>();
  let second = false;
  const writer = pullsWriter(
    () => (sql, params) => {
      const numbers = params.find(([key]) => key === "numbers")?.[1];
      if (second && numbers)
        for (const number of numbers.slice(1, -1).split(",")) listed.add(Number(number));
      return read(sql, params);
    },
    routes
  );
  try {
    await writer.publish({ state: fixtureState, cut: fixtureCuts.first });
    second = true;
    const { id } = await writer.publish({ state: fixtureState, cut: fixtureCuts.second });
    return await use({
      db: writer.db,
      generation: id,
      listed: [...listed].sort((a, b) => a - b),
      fetch: writer.fetch,
    });
  } finally {
    await writer.close();
  }
}

let saved: Promise<Record<string, Recording[]>> | undefined;
const savedRecordings = () => {
  saved ??= Bun.file(new URL("./recorded-sql.json", import.meta.url)).json();
  return saved;
};

/** The recorded store answers of one state; the two-refresh fixture's by default. */
export async function replayPullsSql(state = fixtureState) {
  const recordings = (await savedRecordings())[state];
  assert(recordings, `No recorded Pulls SQL for the state ${state}`);
  return replaySql(recordings);
}

/** The recorded store answers of every state. */
export async function replayStates(): Promise<States> {
  const all = await savedRecordings();
  const replays = new Map<string, ReturnType<typeof replaySql>>();
  return (state) => {
    let replay = replays.get(state);
    if (!replay) {
      const recordings = all[state];
      assert(recordings, `No recorded Pulls SQL for the state ${state}`);
      replay = replaySql(recordings);
      replays.set(state, replay);
    }
    return replay.read;
  };
}

function eventsOf(db: Database, number: number) {
  return db
    .query(
      "SELECT id, kind, outcome, CASE WHEN undated = 0 THEN timeline END AS native, visible, until, unknown_from AS unknownFrom FROM pulls_event WHERE repo = ? AND number = ? ORDER BY id, visible"
    )
    .all(fixtureRepo, number);
}

const version = (
  id: string,
  kind: string,
  outcome: string | null,
  native: Time | null,
  visible: Time,
  { until = null, unknownFrom = null }: { until?: Time | null; unknownFrom?: Time | null } = {}
) => ({ id, kind, outcome, native, visible, until, unknownFrom });

/** The Pulls tables the two refreshes publish from the fixture's store rows. */
export function checkRefresh({ db, listed }: PullsFixture) {
  assert.deepEqual(listed, [7, 8, 10, 11]);
  const attempt = `attempt:${run}:1`;
  const started = clock("16:10:16.400");
  const day22 = (time: string) => clock(time, "2026-12-22");
  assert.deepEqual(eventsOf(db, 7), [
    version(attempt, "attempt", "failure", started, clock("16:10:20.000"), {
      unknownFrom: started,
    }),
    version("check:555", "unresolved", "failure", null, clock("16:10:19.827")),
    version(`check:${checkJob}`, "unresolved", "failure", null, clock("16:10:19.827"), {
      until: clock("16:10:20.900"),
    }),
    version("decision:102", "decision", "approved", clock("16:10:15.000"), clock("16:10:19.827")),
    version(
      "decision:104",
      "decision",
      "changes_requested",
      day22("20:00:00.000"),
      day22("20:00:01.000")
    ),
    version("dismissal:104", "decision", "dismissed", null, day22("21:00:00.000")),
    version(`job:${runJob}`, "job", "success", clock("16:10:18.700"), clock("16:10:19.000"), {
      unknownFrom: clock("16:10:18.700"),
    }),
    version(`job:${checkJob}`, "job", "failure", clock("16:10:20.900"), clock("16:10:21.000"), {
      unknownFrom: clock("16:10:20.900"),
    }),
    version("review:102", "review", "approved", clock("16:10:15.000"), clock("16:10:19.827")),
    version(
      "review:104",
      "review",
      "changes_requested",
      day22("20:00:00.000"),
      day22("20:00:01.000")
    ),
    version("review:105", "review", "commented", clock("16:30:00.000"), clock("16:30:01.000")),
  ]);
  assert.deepEqual(eventsOf(db, 10), [
    version(`check:${otherPullJob}`, "unresolved", "success", null, clock("16:11:00.000"), {
      until: clock("16:11:59.000"),
    }),
    version(
      "decision:110",
      "decision",
      "changes_requested",
      clock("21:01:59.000"),
      clock("21:02:00.000")
    ),
    version("dismissal:110", "decision", "dismissed", null, clock("21:03:00.000")),
    version(`job:${otherPullJob}`, "job", "success", clock("16:11:59.000"), clock("16:12:00.000"), {
      unknownFrom: clock("16:11:59.000"),
    }),
    version(
      "review:110",
      "review",
      "changes_requested",
      clock("21:01:59.000"),
      clock("21:02:00.000")
    ),
  ]);
  assert.deepEqual(
    db
      .query(
        "SELECT number, state, received, head_sha FROM pulls_snapshot ORDER BY number, received"
      )
      .all(),
    [
      { number: 7, state: "draft", received: day22("22:30:00.000"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: day22("23:00:00.000"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: clock("16:10:10.000"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: clock("16:20:00.000"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: clock("21:01:00.000"), head_sha: "d4e5f6" },
      { number: 8, state: "closed", received: clock("15:00:01.000"), head_sha: "a1b2c3" },
      { number: 11, state: "merged", received: clock("14:00:01.000"), head_sha: "a1b2c3" },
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
        native: day22("22:30:00.000"),
        received: day22("22:30:00.000"),
      },
      {
        number: 7,
        action: "enqueued",
        reason: "",
        native: clock("16:20:00.000"),
        received: clock("16:20:00.000"),
      },
      {
        number: 7,
        action: "dequeued",
        reason: "CI_FAILURE",
        native: clock("16:20:00.000"),
        received: clock("21:01:00.000"),
      },
    ]
  );
  assert.deepEqual(
    db
      .query(
        "SELECT number, state, decision, github_head FROM pulls_pull WHERE number < 200 ORDER BY number"
      )
      .all(),
    [
      { number: 7, state: "draft", decision: "approved", github_head: "d4e5f6" },
      { number: 8, state: "merged", decision: null, github_head: "a1b2c3" },
      { number: 10, state: "unknown", decision: "unknown", github_head: null },
      { number: 11, state: "merged", decision: null, github_head: "a1b2c3" },
    ]
  );
  assert.deepEqual(
    db
      .query(
        "SELECT count(*) AS pulls, min(number) AS low, max(number) AS high FROM pulls_pull WHERE number >= 200 AND state = 'unknown'"
      )
      .get(),
    { pulls: 51, low: 200, high: 250 }
  );
}

/** The list, and the detail of a pull request on both sides of its review's receipt. */
export async function checkRoutes({ fetch, generation }: PullsFixture) {
  async function get(path: string, params: Record<string, string>) {
    const query = new URLSearchParams({
      root: "DEMO-1",
      from: new Date(clock("16:10:14.000")).toISOString(),
      to: new Date(clock("16:10:17.000")).toISOString(),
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
  const observedAt = new Date(fixtureCuts.second.to).toISOString();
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
          repo: fixtureRepo,
          number: "7",
          generation,
          observedAt: new Date(clock(cutoff)).toISOString(),
        })
      )
      .events.map(({ id }) => id);
  assert(!(await detail("16:10:19.826")).includes("review:102"));
  assert((await detail("16:10:19.827")).includes("review:102"));
}

async function readClickHouse(tq: string, sql: string) {
  const child = Bun.spawn([tq, "sql", "--format", "JSONEachRow", "-"], {
    stdin: new Blob([`${sql}\nSETTINGS max_execution_time = 30, max_memory_usage = 1500000000`]),
    stdout: "pipe",
    stderr: "pipe",
    timeout: 60_000,
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  assert(code === 0, `Synthetic ClickHouse read failed (${code}): ${stderr}`);
  return stdout;
}

function stateRows(state: string) {
  if (state === fixtureState) return fixtureRows();
  const rows = storageStates[state];
  assert(rows, `No store rows for the state ${state}`);
  return rows();
}

if (import.meta.main) {
  const tq = Bun.which("tq");
  assert(
    tq,
    "Install tq and sign in to the transcript store, then run `bun server/surfaces/pulls/sql-fixture.ts` from packages/activity to re-record recorded-sql.json."
  );
  const recorders = new Map<string, ReturnType<typeof recordSql>>();
  const live: States = (state) => {
    let recorder = recorders.get(state);
    if (!recorder) {
      const rows = stateRows(state);
      recorder = recordSql((sql, params) => readClickHouse(tq, syntheticQuery(sql, params, rows)));
      recorders.set(state, recorder);
    }
    return recorder.read;
  };
  const sequences: (readonly Step[])[] = [];
  for (const name of Object.keys(incrementalCases)) {
    const { incremental, full } = incrementalSteps(name);
    sequences.push(incremental, full);
  }
  for (const name of Object.keys(storageSequences) as (keyof typeof storageSequences)[])
    sequences.push(storageSequences[name], freshSteps(name));
  const tasks = [
    () => runPullsSqlFixture(live(fixtureState), checkRefresh),
    ...sequences.map((steps) => () => publishSteps(live, steps, () => undefined)),
    () =>
      publishSteps(live, storageSequences["a fill over two refreshes"], () => undefined, {
        pullsPerRead: fillPullsPerRead,
      }),
    ...(["more changes than one budget", "new credits beyond one budget"] as const).map(
      (name) => () =>
        publishSteps(live, storageSequences[name], () => undefined, {
          pullsPerRead: fillPullsPerRead,
        })
    ),
  ];
  await Promise.all(
    Array.from({ length: 8 }, async () => {
      for (let task = tasks.shift(); task; task = tasks.shift()) await task();
    })
  );
  const recorded = Object.fromEntries(
    [...recorders].sort(([a], [b]) => (a < b ? -1 : 1)).map(([state, r]) => [state, r.recordings()])
  );
  await Bun.write(
    new URL("./recorded-sql.json", import.meta.url),
    `${JSON.stringify(recorded, null, 2)}\n`
  );
  const count = Object.values(recorded).reduce((total, rows) => total + rows.length, 0);
  console.log(`${count} synthetic ClickHouse responses recorded for the Pulls refresh.`);
}
