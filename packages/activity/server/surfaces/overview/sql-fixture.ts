import type { Database } from "bun:sqlite";
import assert from "node:assert/strict";
import { type BoundParameters, recordSql } from "../../sources/sql-workload";
import { createReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { checkinHistorySql, checkinWindowSql, windowSliceMs } from "./checkin/storage";
import { migrations, refresh } from "./index";
import { openPrerequisites } from "./work/read";
import { workCommentsSql, workSnapshotsSql } from "./work/source";

type ReadSql = (sql: string, params: BoundParameters) => string | Promise<string>;
type Value = string | number | bigint | null | Date | readonly Value[];

const day = "2026-12-23";
const at = (clock: string, date = day) => Date.parse(`${date}T${clock}Z`);
const cut = {
  from: at("21:00:24.364", "2026-12-22"),
  to: at("21:00:24.364"),
  observedAt: at("21:05:00.000"),
};
const uuid = (n: number) =>
  `${n.toString(16).padStart(8, "0")}-0000-4000-8000-${n.toString(16).padStart(12, "0")}`;
const time = (ms: number) => new Date(ms);
const seconds = (ms: number) => new Date(ms).toISOString().replace(".000Z", "Z");

const repo = "demo/overview-receipts";
const root = "DEMO-1";
const waiting = "DEMO-2";
const blocker = "DEMO-3";
const person = "person@example.com";
const agent = uuid(0x100);
const otherAgent = uuid(0x101);
const commit = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const deployedAt = at("08:30:00.000");
const asks = { open: uuid(1), answered: uuid(2), recent: uuid(3), closed: uuid(4) };
const comments = {
  inAsk: uuid(0x11),
  estimate: uuid(0x12),
  early: uuid(0x13),
  afterCut: uuid(0x14),
  late: uuid(0x15),
  unproven: uuid(0x16),
};

const sources: Sources = {
  async *issues() {},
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

type DispatchEvent = {
  id: number;
  type: string;
  key: string;
  issued: number;
  written?: number;
  actor: readonly [kind: string, id: string];
  payload: Record<string, unknown>;
};

const snapshot = (key: string, fields: Record<string, unknown>) => ({
  key,
  project: "DEMO",
  title: "Example waiting issue",
  status: "todo",
  assignee: person,
  parent: root,
  ancestors: [root],
  blocked_by: [],
  labels: ["type:task"],
  ...fields,
});
const comment = (id: string, body: string, fields: Record<string, unknown> = {}) => ({
  id,
  body,
  ask_id: null,
  reply_to: null,
  body_truncated: false,
  author: { id: agent, kind: "session", proven: true },
  ...fields,
});
const ask = (id: string, state: string) => ({
  id,
  kind: "decision",
  question: "Which example ships first?",
  state,
});
const user = ["user", person] as const;
const session = ["session", agent] as const;
const system = ["system", ""] as const;

const dispatch = {
  blockerOpened: {
    id: 1001,
    type: "issue.created",
    key: blocker,
    issued: at("09:00:00.000", "2026-12-10"),
    actor: user,
    payload: snapshot(blocker, { title: "Example prerequisite", status: "in_progress" }),
  },
  waitingOpened: {
    id: 1002,
    type: "issue.created",
    key: waiting,
    issued: at("10:00:00.000", "2026-12-01"),
    actor: user,
    payload: snapshot(waiting, {}),
  },
  linkRecorded: {
    id: 1003,
    type: "issue.updated",
    key: waiting,
    issued: at("10:00:00.000"),
    actor: session,
    payload: snapshot(waiting, { blocked_by: [blocker], changed: ["blocked_by"] }),
  },
  titleEdited: {
    id: 1004,
    type: "issue.updated",
    key: waiting,
    issued: at("19:00:00.000"),
    actor: session,
    payload: snapshot(waiting, {
      title: "Example waiting issue, renamed",
      blocked_by: [blocker],
      changed: ["title"],
    }),
  },
  blockerDoneLate: {
    id: 1005,
    type: "issue.updated",
    key: blocker,
    issued: at("20:30:00.000"),
    written: at("21:06:00.000"),
    actor: session,
    payload: snapshot(blocker, {
      title: "Example prerequisite",
      status: "done",
      changed: ["status"],
    }),
  },
  askOpened: {
    id: 1006,
    type: "ask.opened",
    key: waiting,
    issued: at("22:00:00.000", "2026-12-22"),
    actor: session,
    payload: ask(asks.open, "open"),
  },
  askReply: {
    id: 1007,
    type: "comment.created",
    key: waiting,
    issued: at("09:00:00.000"),
    actor: session,
    payload: comment(comments.inAsk, "ETA: 2026-12-30", { ask_id: asks.open }),
  },
  estimate: {
    id: 1008,
    type: "comment.created",
    key: waiting,
    issued: at("12:00:00.000"),
    actor: session,
    payload: comment(comments.estimate, "ETA: 2026-12-28"),
  },
  estimateEdited: {
    id: 1009,
    type: "comment.edited",
    key: waiting,
    issued: at("13:00:00.000"),
    actor: session,
    payload: comment(comments.estimate, "ETA: 2026-12-29"),
  },
  unprovenEstimate: {
    id: 1010,
    type: "comment.created",
    key: blocker,
    issued: at("11:00:00.000"),
    actor: ["session", otherAgent],
    payload: comment(comments.unproven, "Owner estimate: 2026-12-31", {
      author: { id: otherAgent, kind: "session", proven: false },
    }),
  },
  beforeWindow: {
    id: 1011,
    type: "comment.created",
    key: waiting,
    issued: at("20:00:00.000", "2026-12-22"),
    actor: session,
    payload: comment(comments.early, "Example note before the window."),
  },
  afterCut: {
    id: 1012,
    type: "comment.created",
    key: waiting,
    issued: at("21:02:00.000"),
    actor: session,
    payload: comment(comments.afterCut, "Example note after the cut."),
  },
  receivedLate: {
    id: 1013,
    type: "comment.created",
    key: waiting,
    issued: at("20:59:00.000"),
    written: at("21:06:00.000"),
    actor: session,
    payload: comment(comments.late, "Example note received after the observation."),
  },
  credit: {
    id: 1014,
    type: "issue.pull_request_attribution_changed",
    key: blocker,
    issued: at("14:00:00.000"),
    actor: system,
    payload: {
      from: waiting,
      to: blocker,
      repo,
      number: 42,
      reason: `${blocker} named in the title`,
      source: "title_body",
      url: `https://github.com/${repo}/pull/42`,
    },
  },
  deployed: {
    id: 1015,
    type: "deploy.recorded",
    key: waiting,
    issued: at("08:35:00.000"),
    actor: system,
    payload: {
      commit,
      deployed_at: seconds(deployedAt),
      program: "example-service",
      repo,
      source: "route",
    },
  },
  answered: {
    id: 1016,
    type: "ask.answered",
    key: waiting,
    issued: at("15:00:00.000"),
    actor: user,
    payload: ask(asks.answered, "answered"),
  },
  answeredRecently: {
    id: 1017,
    type: "ask.answered",
    key: waiting,
    issued: at("20:45:00.000"),
    actor: user,
    payload: ask(asks.recent, "answered"),
  },
  answeredClosed: {
    id: 1018,
    type: "ask.answered",
    key: waiting,
    issued: at("14:00:00.000"),
    actor: user,
    payload: ask(asks.closed, "answered"),
  },
} satisfies Record<string, DispatchEvent>;
const written = ({ issued, written }: DispatchEvent) => written ?? issued + 500;

const quote = (value: string) =>
  `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'").replaceAll("\n", "\\n")}'`;

function literal(value: Value): string {
  if (value === null) return "NULL";
  if (value instanceof Date) return quote(value.toISOString().replace("T", " ").replace("Z", ""));
  if (Array.isArray(value)) return `[${value.map(literal).join(",")}]`;
  if (typeof value === "number" || typeof value === "bigint") return String(value);
  return quote(value as string);
}

function relation(structure: string, rows: readonly (readonly Value[])[]) {
  return `values(${quote(structure)},\n    ${rows
    .map((row) => `(${row.map(literal).join(", ")})`)
    .join(",\n    ")})`;
}

const utc = (precision = 3) => `DateTime64(${precision}, 'UTC')`;

const relations: Record<string, string> = {
  "events.dispatch_events_public": relation(
    `event_id UInt64, type LowCardinality(String), project LowCardinality(String), issue_key String, artifact_id String, actor_kind LowCardinality(String), actor_id String, issued_at ${utc()}, payload String, written_at ${utc()}`,
    Object.values(dispatch).map((event: DispatchEvent) => [
      event.id,
      event.type,
      "DEMO",
      event.key,
      "",
      event.actor[0],
      event.actor[1],
      time(event.issued),
      JSON.stringify(event.payload),
      time(written(event)),
    ])
  ),
};

const sourceNames = new Map<string, string>([
  [checkinHistorySql, "checkin-history"],
  [checkinWindowSql, "checkin-window"],
  [workSnapshotsSql, "work-snapshots"],
  [workCommentsSql, "work-comments"],
]);

const parameterShapes: Record<string, RegExp> = {
  Int64: /^-?\d+$/,
  UInt32: /^\d+$/,
  "Array(String)": /^\[(?:'[a-z0-9_.-]+'(?:,'[a-z0-9_.-]+')*)?\]$/,
};

/**
 * The emitted SQL with each parameter bound inline and each store relation replaced by its
 * synthetic rows, refusing SQL that could read any other relation.
 * The rows use the production column types, and each rule has a negative case: a Dispatch receipt
 * after the observation cutoff, a comment before the retained window, and an estimate in an open
 * ask's thread and one by an unproven author.
 * A relation read with `FINAL` holds only the rows that `FINAL` returns.
 */
export function syntheticQuery(sql: string, params: BoundParameters) {
  assert(sourceNames.has(sql), "The Overview recorder accepts only emitted Overview source SQL.");
  const values = new Map(params);
  const bound = sql.replace(/\{(\w+):([^}]+)\}/g, (_, name: string, type: string) => {
    const value = values.get(name);
    assert(value !== undefined, `Missing synthetic parameter ${name}`);
    assert(parameterShapes[type]?.test(value), `Unexpected synthetic ${type} parameter ${name}`);
    return `CAST(${value}, '${type}')`;
  });
  const inline = bound.replace(/\b(?:events|transcripts)\.\w+(?:\s+FINAL\b)?/g, (name) => {
    const key = name.replace(/\s+/g, " ");
    const rows = relations[key];
    assert(rows, `No synthetic relation for ${key}`);
    return `(SELECT * FROM ${rows})`;
  });
  const masked = inline.replace(/'(?:\\.|[^'\\])*'|\/\*[^*]*\*\/|--[^\n]*/g, (text) =>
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
  return inline;
}

function readClickHouse(tq: string, sql: string) {
  const settings = "max_execution_time = 30, max_memory_usage = 1500000000";
  const query = /\bSETTINGS\s+[\w\s=,']+$/.test(sql)
    ? `${sql}, ${settings}`
    : `${sql}\nSETTINGS ${settings}`;
  const output = Bun.spawnSync([tq, "sql", "--format", "JSONEachRow", "-"], {
    stdin: Buffer.from(query),
    stdout: "pipe",
    stderr: "pipe",
    timeout: 60_000,
  });
  assert(
    output.success,
    `Synthetic ClickHouse read failed (${output.exitCode}): ${output.stderr.toString()}`
  );
  return output.stdout.toString();
}

export interface OverviewFixture {
  /** The read model the refresh published. */
  db: Database;
  /** Each store read in the order sent, by source query, with its bound parameters. */
  reads: { name: string; params: Record<string, string> }[];
}

/**
 * Serve `read` as the store, publish one refresh of the Overview's check-in and work records
 * through the real reader and writer, and give the results to `use`.
 */
export async function runOverviewSqlFixture<T>(
  read: ReadSql,
  use: (fixture: OverviewFixture) => T | Promise<T>
) {
  let error: unknown;
  const reads: OverviewFixture["reads"] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      try {
        const fields = await request.formData();
        const query = fields.get("query");
        assert(typeof query === "string");
        fields.delete("query");
        const params = Array.from(fields, ([key, value]): [string, string] => {
          assert(key.startsWith("param_") && typeof value === "string");
          return [key.slice(6), value];
        });
        const sql = query.replaceAll("\r\n", "\n");
        reads.push({
          name: sourceNames.get(sql) ?? sql.slice(0, 40),
          params: Object.fromEntries(params),
        });
        return new Response(await read(sql, params));
      } catch (cause) {
        error ??= cause;
        return new Response("Fixture SQL failed", { status: 500 });
      }
    },
  });
  const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href });
  const registry = registerSurfaces([{ routes: () => [], migrations, refresh }], store);
  const model = registry.openWriter(":memory:");
  try {
    await model.refresh(sources, cut, AbortSignal.timeout(120_000));
    if (error !== undefined) throw error;
    return await use({ db: model.db, reads });
  } catch (cause) {
    throw error ?? cause;
  } finally {
    model.close();
    await server.stop(true);
  }
}

const row = (event: DispatchEvent) => ({
  seq: event.id,
  at: event.issued,
  observed: written(event),
});

/**
 * The check-in's Dispatch records: issue states, asks, credit and deployments for all recorded
 * time, and comments only from the day-sliced reads of the retained window, each as received by
 * the observation cutoff.
 */
export function checkCheckin({ db, reads }: OverviewFixture) {
  const slices = reads
    .filter(({ name }) => name === "checkin-window")
    .map(({ params }) => [Number(params.sliceFrom), Number(params.sliceTo)] as const)
    .sort(([a], [b]) => a - b);
  assert(slices.length > 1, "The window read was not sliced.");
  assert.equal(slices[0]?.[0], cut.from);
  slices.forEach(([from, to], index) => {
    assert(to > from && to - from <= windowSliceMs);
    if (index > 0) assert.equal(from, slices[index - 1]?.[1]);
  });
  assert((slices.at(-1)?.[1] ?? 0) > cut.observedAt);
  assert.deepEqual(
    db.query("SELECT seq FROM checkin_dispatch ORDER BY seq").values().flat(),
    [
      dispatch.blockerOpened,
      dispatch.waitingOpened,
      dispatch.linkRecorded,
      dispatch.titleEdited,
      dispatch.askOpened,
      dispatch.askReply,
      dispatch.estimate,
      dispatch.estimateEdited,
      dispatch.unprovenEstimate,
      dispatch.afterCut,
      dispatch.credit,
      dispatch.deployed,
      dispatch.answered,
      dispatch.answeredRecently,
      dispatch.answeredClosed,
    ].map(({ id }) => id)
  );
  const read = (event: DispatchEvent, columns: string) =>
    db
      .query(`SELECT seq, at, observed, ${columns} FROM checkin_dispatch WHERE seq = ?`)
      .get(event.id);
  assert.deepEqual(read(dispatch.askOpened, "object_id, state, ask_id"), {
    ...row(dispatch.askOpened),
    object_id: asks.open,
    state: "open",
    ask_id: null,
  });
  assert.deepEqual(read(dispatch.askReply, "object_id, ask_id"), {
    ...row(dispatch.askReply),
    object_id: comments.inAsk,
    ask_id: asks.open,
  });
  assert.deepEqual(read(dispatch.estimate, "object_id, ask_id"), {
    ...row(dispatch.estimate),
    object_id: comments.estimate,
    ask_id: null,
  });
  assert.deepEqual(read(dispatch.credit, "credit, repo, number, native_at"), {
    ...row(dispatch.credit),
    credit: blocker,
    repo,
    number: 42,
    native_at: null,
  });
  assert.deepEqual(read(dispatch.deployed, "revision, repo, native_at"), {
    ...row(dispatch.deployed),
    revision: commit,
    repo,
    native_at: deployedAt,
  });
}

/**
 * The work snapshots and estimate comments at the cutoff, and a prerequisite dated from the first
 * snapshot that holds its link, not from the waiting issue's later title edit.
 */
export function checkWork({ db }: OverviewFixture) {
  assert.deepEqual(
    db
      .query(
        "SELECT issue_key, at, observed_at, title, state FROM overview_work_snapshot ORDER BY issue_key, at"
      )
      .all(),
    (
      [
        [dispatch.waitingOpened, "Example waiting issue"],
        [dispatch.linkRecorded, "Example waiting issue"],
        [dispatch.titleEdited, "Example waiting issue, renamed"],
        [dispatch.blockerOpened, "Example prerequisite"],
      ] satisfies [DispatchEvent, string][]
    ).map(([event, title]) => ({
      issue_key: event.key,
      at: event.issued,
      observed_at: written(event),
      title,
      state: "open",
    }))
  );
  assert.deepEqual(
    db.query("SELECT issue_key, at, blocker FROM overview_work_edge ORDER BY at").all(),
    [dispatch.linkRecorded, dispatch.titleEdited].map(({ issued }) => ({
      issue_key: waiting,
      at: issued,
      blocker,
    }))
  );
  assert.deepEqual(
    db
      .query("SELECT issue_key, id, at, author, estimate FROM overview_work_comment ORDER BY at")
      .all(),
    [dispatch.estimate, dispatch.estimateEdited].map(({ key, issued, payload }) => ({
      issue_key: key,
      id: comments.estimate,
      at: issued,
      author: agent,
      estimate: payload.body,
    }))
  );
  assert.deepEqual(Object.fromEntries(openPrerequisites(db, [waiting], cut.to, cut.observedAt)), {
    [waiting]: {
      issueKey: waiting,
      blocker,
      open: 1,
      linkedAt: dispatch.linkRecorded.issued,
      linkObservedAt: written(dispatch.linkRecorded),
    },
  });
  assert.equal(
    openPrerequisites(db, [waiting], dispatch.linkRecorded.issued - 1, cut.observedAt).size,
    0
  );
}

if (import.meta.main) {
  const tq = Bun.which("tq");
  assert(
    tq,
    "Install tq and sign in to the transcript store, then run `bun server/surfaces/overview/sql-fixture.ts` from packages/activity to re-record recorded-sql.json."
  );
  const recording = recordSql((sql, params) => readClickHouse(tq, syntheticQuery(sql, params)));
  await runOverviewSqlFixture(recording.read, (fixture) => {
    checkCheckin(fixture);
    checkWork(fixture);
  });
  const rows = recording.recordings();
  await Bun.write(
    new URL("./recorded-sql.json", import.meta.url),
    `${JSON.stringify(rows, null, 2)}\n`
  );
  console.log(`${rows.length} synthetic ClickHouse responses recorded for the Overview.`);
}
