import type { Database } from "bun:sqlite";
import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type BoundParameters, recordSql } from "../../sources/sql-workload";
import { createReader } from "../../sources/store";
import { storeAnswer } from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { checkinHistorySql, checkinWindowSql, windowSliceMs } from "./checkin/storage";
import { migrations, refresh } from "./index";
import { openPrerequisites } from "./work/prerequisites";
import {
  decodeLife,
  decodeSnapshot,
  workCommentChangesSql,
  workCommentsSql,
  workLivesKeyedSql,
  workLivesSql,
  workSnapshotChangesSql,
  workSnapshotsSql,
} from "./work/source";

type ReadSql = (sql: string, params: BoundParameters) => string | Promise<string>;
type Value = string | number | bigint | null | Date | readonly Value[];

const day = "2026-12-23";
const at = (clock: string, date = day) => Date.parse(`${date}T${clock}Z`);
const cut = {
  from: at("21:00:24.364", "2026-12-22"),
  to: at("21:00:24.364"),
  observedAt: at("21:05:00.000"),
};
const nextCut = {
  from: at("21:15:24.364", "2026-12-22"),
  to: at("21:15:24.364"),
  observedAt: at("21:20:00.000"),
};
const uuid = (n: number) =>
  `${n.toString(16).padStart(8, "0")}-0000-4000-8000-${n.toString(16).padStart(12, "0")}`;
const time = (ms: number) => new Date(ms);
const seconds = (ms: number) => new Date(ms).toISOString().replace(".000Z", "Z");

const repo = "demo/overview-receipts";
const root = "DEMO-1";
const waiting = "DEMO-2";
const blocker = "DEMO-3";
const quiet = "DEMO-4";
const filedAfterCut = "DEMO-5";
const changedAfterCut = "DEMO-6";
const unreceived = "DEMO-7";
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
  becomesEstimate: uuid(0x17),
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
  visible?: number;
  actor: readonly [kind: string, id: string];
  payload: Record<string, unknown>;
};

const held = (at: number) => ({ actor: { id: agent, kind: "session" }, at: seconds(at) });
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
  priority: null,
  resolved_priority: null,
  claim: null,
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
const ask = (id: string, state: string, fields: Record<string, unknown> = {}) => ({
  id,
  kind: "decision",
  question: "Which example ships first?",
  state,
  ...fields,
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
    payload: snapshot(blocker, {
      title: "Example prerequisite",
      status: "in_progress",
      priority: 0,
      resolved_priority: 0,
      claim: held(at("09:30:00.000", "2026-12-10")),
    }),
  },
  waitingOpened: {
    id: 1002,
    type: "issue.created",
    key: waiting,
    issued: at("10:00:00.000", "2026-12-01"),
    actor: user,
    payload: snapshot(waiting, { resolved_priority: 1 }),
  },
  linkRecorded: {
    id: 1003,
    type: "issue.updated",
    key: waiting,
    issued: at("10:00:00.000"),
    actor: session,
    payload: snapshot(waiting, {
      blocked_by: [blocker],
      changed: ["blocked_by"],
      resolved_priority: 1,
    }),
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
      priority: 2,
      resolved_priority: 1,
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
    payload: ask(asks.open, "open", { asked_of: person }),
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
    payload: ask(asks.answered, "answered", { asked_of: null }),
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
  changedAfterCut: {
    id: 1019,
    type: "issue.updated",
    key: changedAfterCut,
    issued: at("21:03:00.000"),
    actor: session,
    payload: snapshot(changedAfterCut, {
      title: "Example issue changed after the cut",
      status: "in_progress",
      changed: ["status"],
    }),
  },
  unreceivedOpened: {
    id: 1020,
    type: "issue.created",
    key: unreceived,
    issued: at("20:00:00.000"),
    written: at("21:06:00.000"),
    actor: user,
    payload: snapshot(unreceived, { title: "Example issue received after the observation" }),
  },
  waitingShownLate: {
    id: 1025,
    type: "issue.updated",
    key: waiting,
    issued: at("20:50:00.000"),
    written: at("21:00:00.000"),
    visible: at("21:10:00.000"),
    actor: session,
    payload: snapshot(waiting, {
      title: "Example waiting issue, renamed",
      status: "in_progress",
      blocked_by: [blocker],
      changed: ["status"],
      priority: 2,
      resolved_priority: 1,
    }),
  },
  estimateShownLate: {
    id: 1026,
    type: "comment.edited",
    key: waiting,
    issued: at("20:55:00.000"),
    written: at("21:01:00.000"),
    visible: at("21:12:00.000"),
    actor: session,
    payload: comment(comments.estimate, "ETA: 2026-12-30"),
  },
  retitledAfterCut: {
    id: 1021,
    type: "issue.updated",
    key: blocker,
    issued: at("21:01:00.000"),
    actor: session,
    payload: snapshot(blocker, {
      title: "Example prerequisite, retitled",
      status: "in_progress",
      changed: ["title"],
    }),
  },
  noteCreated: {
    id: 1022,
    type: "comment.created",
    key: waiting,
    issued: at("18:00:00.000"),
    actor: session,
    payload: comment(comments.becomesEstimate, "Example note that becomes an estimate."),
  },
  estimateRevised: {
    id: 1023,
    type: "comment.edited",
    key: waiting,
    issued: at("21:07:00.000"),
    actor: session,
    payload: comment(comments.estimate, "ETA: 2026-12-31"),
  },
  noteEstimated: {
    id: 1024,
    type: "comment.edited",
    key: waiting,
    issued: at("21:08:00.000"),
    actor: session,
    payload: comment(comments.becomesEstimate, "ETA: 2027-01-04"),
  },
} satisfies Record<string, DispatchEvent>;
const written = ({ issued, written }: DispatchEvent) => written ?? issued + 500;

type Life = {
  key: string;
  title: string;
  labels: string[];
  status: [at: number, to: string][];
  assignee: [at: number, to: string][];
  blocked: [at: number, by: string[]][];
};
const filed = (life: Life) => life.status[0]?.[0] ?? 0;
const quietTimes = {
  filed: at("09:00:00.000", "2026-12-05"),
  todo: at("10:00:00.000", "2026-12-06"),
  assigned: at("10:00:00.000", "2026-12-07"),
  blocked: at("10:00:00.000", "2026-12-08"),
  started: at("21:30:00.000"),
  released: at("22:00:00.000"),
};
const lives = {
  quiet: {
    key: quiet,
    title: "Example quiet issue",
    labels: ["type:task"],
    status: [
      [quietTimes.filed, "triage"],
      [quietTimes.todo, "todo"],
      [quietTimes.started, "in_progress"],
    ],
    assignee: [
      [quietTimes.filed, ""],
      [quietTimes.assigned, person],
      [quietTimes.released, ""],
    ],
    blocked: [
      [quietTimes.filed, []],
      [quietTimes.blocked, [blocker]],
      [quietTimes.released, []],
    ],
  },
  recorded: {
    key: waiting,
    title: "Example waiting issue, renamed",
    labels: ["type:task"],
    status: [
      [dispatch.waitingOpened.issued, "todo"],
      [at("18:00:00.000"), "done"],
    ],
    assignee: [[dispatch.waitingOpened.issued, person]],
    blocked: [
      [dispatch.waitingOpened.issued, []],
      [dispatch.linkRecorded.issued, [blocker]],
    ],
  },
  changedAfterCut: {
    key: changedAfterCut,
    title: "Example issue changed after the cut",
    labels: [],
    status: [
      [at("09:00:00.000", "2026-12-02"), "backlog"],
      [dispatch.changedAfterCut.issued, "in_progress"],
    ],
    assignee: [[at("09:00:00.000", "2026-12-02"), ""]],
    blocked: [[at("09:00:00.000", "2026-12-02"), []]],
  },
  unreceived: {
    key: unreceived,
    title: "Example issue received after the observation",
    labels: [],
    status: [[dispatch.unreceivedOpened.issued, "todo"]],
    assignee: [[dispatch.unreceivedOpened.issued, person]],
    blocked: [[dispatch.unreceivedOpened.issued, []]],
  },
  filedAfterCut: {
    key: filedAfterCut,
    title: "Example issue filed after the cut",
    labels: [],
    status: [[at("21:10:00.000"), "todo"]],
    assignee: [[at("21:10:00.000"), ""]],
    blocked: [[at("21:10:00.000"), []]],
  },
  malformedKey: {
    key: "DEMO-0",
    title: "Example row whose key is not an issue key",
    labels: [],
    status: [[at("09:00:00.000", "2026-12-03"), "todo"]],
    assignee: [[at("09:00:00.000", "2026-12-03"), ""]],
    blocked: [[at("09:00:00.000", "2026-12-03"), []]],
  },
} satisfies Record<string, Life>;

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

const relationsAt = (observedAt: number): Record<string, string> => ({
  "events.dispatch_events_public": relation(
    `event_id UInt64, type LowCardinality(String), project LowCardinality(String), issue_key String, artifact_id String, actor_kind LowCardinality(String), actor_id String, issued_at ${utc()}, payload String, written_at ${utc()}`,
    Object.values(dispatch)
      .filter((event: DispatchEvent) => event.visible === undefined || event.visible <= observedAt)
      .map((event: DispatchEvent) => [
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
  "events.issue_lives_public": relation(
    `project LowCardinality(String), issue_key String, title String, issue_type String, type_reason String, labels Array(String), filed_at ${utc()}, status String, status_at Array(${utc()}), status_to Array(String), blocked_at Array(${utc()}), blocked_by Array(Array(String)), assignee_at Array(${utc()}), assignee_to Array(String), done_at Nullable(${utc()}), done_count UInt16, closed_at Nullable(${utc()}), last_event_at ${utc()}`,
    Object.values(lives).map((life: Life) => {
      const done = life.status.find(([, to]) => to === "done")?.[0] ?? null;
      const changes = [...life.status, ...life.assignee, ...life.blocked].map(([at]) => at);
      return [
        "DEMO",
        life.key,
        life.title,
        life.labels.length > 0 ? "task" : "unknown",
        life.labels.length > 0 ? "type:task label" : "",
        life.labels,
        time(filed(life)),
        life.status.at(-1)?.[1] ?? "",
        life.status.map(([at]) => time(at)),
        life.status.map(([, to]) => to),
        life.blocked.map(([at]) => time(at)),
        life.blocked.map(([, by]) => by),
        life.assignee.map(([at]) => time(at)),
        life.assignee.map(([, to]) => to),
        done === null ? null : time(done),
        done === null ? 0 : 1,
        done === null ? null : time(done + 50),
        time(Math.max(...changes)),
      ];
    })
  ),
});

const sourceNames = new Map<string, string>([
  [checkinHistorySql, "checkin-history"],
  [checkinWindowSql, "checkin-window"],
  [workSnapshotsSql, "work-snapshots"],
  [workSnapshotChangesSql, "work-snapshot-changes"],
  [workCommentsSql, "work-comments"],
  [workCommentChangesSql, "work-comment-changes"],
  [workLivesSql, "work-lives"],
  [workLivesKeyedSql, "work-lives"],
]);

const parameterShapes: Record<string, RegExp> = {
  Int64: /^-?\d+$/,
  UInt32: /^\d+$/,
  "Array(String)": /^\[(?:'[A-Za-z0-9_.-]+'(?:,'[A-Za-z0-9_.-]+')*)?\]$/,
};

/**
 * The emitted SQL with each parameter bound inline and each store relation replaced by its
 * synthetic rows, refusing SQL that could read any other relation.
 * The rows use the production column types, and each rule has a negative case: a Dispatch receipt
 * after the observation cutoff, a comment before the retained window, and an estimate in an open
 * ask's thread and one by an unproven author.
 * A relation read with `FINAL` holds only the rows that `FINAL` returns. A Dispatch row with a
 * `visible` time is absent from a read observed before it, as a row the store's replica showed
 * late.
 */
export function syntheticQuery(sql: string, params: BoundParameters) {
  assert(sourceNames.has(sql), "The Overview recorder accepts only emitted Overview source SQL.");
  const values = new Map(params);
  const observedAt = values.get("observedAt");
  assert(observedAt !== undefined, "Every Overview source read names its observation.");
  const relations = relationsAt(Number(observedAt));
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

/** Runs a synthetic read on a local `clickhouse local`, which reads only the inline rows. */
function readLocalClickHouse(binary: string, sql: string) {
  const path = mkdtempSync(join(tmpdir(), "overview-sql-"));
  try {
    const output = Bun.spawnSync(
      [
        binary,
        "local",
        "--path",
        path,
        "--max_execution_time",
        "30",
        "--max_memory_usage",
        "1500000000",
        "--output-format",
        "JSONEachRow",
        "--query",
        sql,
      ],
      { stdout: "pipe", stderr: "pipe", timeout: 60_000 }
    );
    assert(
      output.success,
      `Local ClickHouse read failed (${output.exitCode}): ${output.stderr.toString()}`
    );
    return output.stdout.toString();
  } finally {
    rmSync(path, { recursive: true, force: true });
  }
}

export interface OverviewFixture {
  /** The read model the refresh published. */
  db: Database;
  /** Each store read in the order sent, by source query, with its bound parameters and its rows. */
  reads: { name: string; params: Record<string, string>; rows: unknown[] }[];
}

/** The refresh at `nextCut` after the one at `cut`, and a refresh at `nextCut` with nothing kept. */
export interface NextFixture {
  next: OverviewFixture;
  full: OverviewFixture;
}

/**
 * Serve `read` as the store and publish, through the real reader and writer, one refresh of the
 * Overview's check-in and work records at `cut`, then one at `nextCut` on the same read model, and
 * one at `nextCut` on an empty read model. `first` gets the first refresh's model and reads, and
 * `next` the two refreshes at `nextCut`.
 */
export async function runOverviewSqlFixture(
  read: ReadSql,
  checks: {
    first?: (fixture: OverviewFixture) => void;
    next?: (fixture: NextFixture) => void;
  }
) {
  let error: unknown;
  let reads: OverviewFixture["reads"] = [];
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
        const sent: OverviewFixture["reads"][number] = {
          name: sourceNames.get(sql) ?? sql.slice(0, 40),
          params: Object.fromEntries(params),
          rows: [],
        };
        reads.push(sent);
        const ndjson = await read(sql, params);
        sent.rows = ndjson
          .split("\n")
          .filter((line) => line !== "")
          .map((line) => JSON.parse(line));
        return storeAnswer(ndjson);
      } catch (cause) {
        error ??= cause;
        return new Response("Fixture SQL failed", { status: 500 });
      }
    },
  });
  const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href });
  const registry = registerSurfaces([{ routes: () => [], migrations, refresh }], store);
  const kept = registry.openWriter(":memory:");
  const empty = registry.openWriter(":memory:");
  const publish = async (model: typeof kept, at: typeof cut) => {
    reads = [];
    await model.refresh(sources, at, AbortSignal.timeout(120_000));
    if (error !== undefined) throw error;
    return { db: model.db, reads };
  };
  try {
    const first = await publish(kept, cut);
    checks.first?.(first);
    const next = await publish(kept, nextCut);
    const full = await publish(empty, nextCut);
    checks.next?.({ next, full });
  } catch (cause) {
    throw error ?? cause;
  } finally {
    kept.close();
    empty.close();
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
      dispatch.changedAfterCut,
      dispatch.retitledAfterCut,
      dispatch.noteCreated,
    ].map(({ id }) => id)
  );
  const read = (event: DispatchEvent, columns: string) =>
    db
      .query<Record<string, unknown>, [number]>(
        `SELECT seq, at, observed, ${columns} FROM checkin_dispatch WHERE seq = ?`
      )
      .get(event.id);
  assert.deepEqual(read(dispatch.askOpened, "object_id, state, ask_id, asked_of"), {
    ...row(dispatch.askOpened),
    object_id: asks.open,
    state: "open",
    ask_id: null,
    asked_of: person,
  });
  // An ask record that names nobody saves "", and one whose payload has no recipient field null.
  assert.deepEqual(
    [dispatch.answered, dispatch.answeredClosed, dispatch.askReply].map(
      (event) => read(event, "asked_of")?.asked_of
    ),
    ["", null, null]
  );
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
 * The issue lives read returns only the issues filed by the cut with a valid key and no snapshot
 * received by the observation time, each history cut at the cut; their rows show the status,
 * assignee and prerequisites in force at each change, not the life's current ones.
 */
export function checkWork({ db, reads }: OverviewFixture) {
  assert.deepEqual(
    db
      .query(
        `SELECT issue_key, at, observed_at, title, state, priority, resolved_priority, claimed
        FROM overview_work_snapshot WHERE source = 'dispatch' ORDER BY issue_key, at`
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
      priority: event.payload.priority ?? null,
      resolved_priority: event.payload.resolved_priority ?? null,
      claimed: Number(event.payload.claim !== null),
    }))
  );
  const livesRead = reads.filter(({ name }) => name === "work-lives");
  const snapshotKeys = [
    ...new Set(
      reads
        .filter(({ name }) => name === "work-snapshots")
        .flatMap(({ rows }) => rows.map((row) => decodeSnapshot(row).key))
    ),
  ].sort();
  assert.ok(snapshotKeys.includes(waiting));
  assert.deepEqual(
    livesRead.map(({ params }) => params),
    [
      {
        to: String(cut.to),
        observedAt: String(cut.observedAt),
        snapshotKeys: `[${snapshotKeys.map((key) => `'${key}'`).join(",")}]`,
      },
    ]
  );
  const changedFiled = filed(lives.changedAfterCut);
  const unreceivedFiled = filed(lives.unreceived);
  assert.deepEqual(
    livesRead.flatMap(({ rows }) => rows.map(decodeLife)),
    [
      {
        key: quiet,
        project: "DEMO",
        title: lives.quiet.title,
        labels: ["type:task"],
        filedAt: quietTimes.filed,
        statusAt: [quietTimes.filed, quietTimes.todo],
        statusTo: ["triage", "todo"],
        assigneeAt: [quietTimes.filed, quietTimes.assigned],
        assigneeTo: [null, person],
        blockedAt: [quietTimes.filed, quietTimes.blocked],
        blockedBy: [[], [blocker]],
      },
      {
        key: changedAfterCut,
        project: "DEMO",
        title: lives.changedAfterCut.title,
        labels: [],
        filedAt: changedFiled,
        statusAt: [changedFiled],
        statusTo: ["backlog"],
        assigneeAt: [changedFiled],
        assigneeTo: [null],
        blockedAt: [changedFiled],
        blockedBy: [[]],
      },
      {
        key: unreceived,
        project: "DEMO",
        title: lives.unreceived.title,
        labels: [],
        filedAt: unreceivedFiled,
        statusAt: [unreceivedFiled],
        statusTo: ["todo"],
        assigneeAt: [unreceivedFiled],
        assigneeTo: [person],
        blockedAt: [unreceivedFiled],
        blockedBy: [[]],
      },
    ]
  );
  const lifeRow =
    (life: Life, kind: string | null) =>
    (at: number, status: string, owner: string | null, created: number) => ({
      issue_key: life.key,
      at,
      observed_at: at,
      title: life.title,
      status,
      owner,
      state: "open",
      created,
      ancestors: "[]",
      kind,
    });
  const quietRow = lifeRow(lives.quiet, "type:task");
  assert.deepEqual(
    db
      .query(
        `SELECT issue_key, at, observed_at, title, status, owner, state, created, ancestors, kind
        FROM overview_work_snapshot WHERE source = 'life' ORDER BY issue_key, at`
      )
      .all(),
    [
      quietRow(quietTimes.filed, "triage", null, 1),
      quietRow(quietTimes.todo, "todo", null, 0),
      quietRow(quietTimes.assigned, "todo", person, 0),
      quietRow(quietTimes.blocked, "todo", person, 0),
      lifeRow(lives.changedAfterCut, null)(changedFiled, "backlog", null, 1),
      lifeRow(lives.unreceived, null)(unreceivedFiled, "todo", person, 1),
    ]
  );
  assert.deepEqual(
    db.query("SELECT issue_key FROM overview_work_key ORDER BY issue_key").values().flat(),
    [waiting, blocker, quiet, changedAfterCut, unreceived]
  );
  assert.deepEqual(
    db.query("SELECT issue_key, at, blocker FROM overview_work_edge ORDER BY at").all(),
    [
      { issue_key: quiet, at: quietTimes.blocked, blocker },
      ...[dispatch.linkRecorded, dispatch.titleEdited].map(({ issued }) => ({
        issue_key: waiting,
        at: issued,
        blocker,
      })),
    ]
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
  assert.deepEqual(
    Object.fromEntries(openPrerequisites(db, [waiting, quiet], cut.to, cut.observedAt)),
    {
      [waiting]: {
        issueKey: waiting,
        blocker,
        open: 1,
        linkedAt: dispatch.linkRecorded.issued,
        linkObservedAt: written(dispatch.linkRecorded),
      },
      [quiet]: {
        issueKey: quiet,
        blocker,
        open: 1,
        linkedAt: quietTimes.blocked,
        linkObservedAt: quietTimes.blocked,
      },
    }
  );
  assert.equal(
    openPrerequisites(db, [waiting], dispatch.linkRecorded.issued - 1, cut.observedAt).size,
    0
  );
}

const workTables = {
  overview_work_key: "issue_key",
  overview_work_snapshot: "issue_key, at, event_id, observed_at",
  overview_work_edge: "issue_key, at, event_id, observed_at, blocker",
  overview_work_comment: "issue_key, id, at, event_id, observed_at",
};
const workReads = ({ reads }: OverviewFixture) =>
  reads
    .map(({ name }) => name)
    .filter((name) => name.startsWith("work-"))
    .sort();

const eventIds = (reads: OverviewFixture["reads"], name: string, field: "event" | "id") =>
  reads
    .filter((read) => read.name === name)
    .map(({ rows }) =>
      rows.map((row) => Number((row as Record<string, string>)[field])).sort((a, b) => a - b)
    );

/**
 * The work records of the refresh after a kept one: it reads only the snapshots and comment
 * versions the store wrote since that read, a row the store showed only after that read among
 * them, or issued after its window end, and every version of a comment whose first estimate is one
 * of them; its rows equal those of a refresh at the same cut that kept nothing.
 */
export function checkNextWork({ next, full }: NextFixture) {
  assert.deepEqual(workReads(next), [
    "work-comment-changes",
    "work-lives",
    "work-snapshot-changes",
  ]);
  assert.deepEqual(workReads(full), ["work-comments", "work-lives", "work-snapshots"]);
  const changes = {
    to: String(nextCut.to),
    observedAt: String(nextCut.observedAt),
    previousTo: String(cut.to),
  };
  const params = (name: string) => {
    const { lower: _, ...sent } = next.reads.find((read) => read.name === name)?.params ?? {};
    return sent;
  };
  assert.deepEqual(params("work-snapshot-changes"), changes);
  assert.deepEqual(params("work-comment-changes"), {
    ...changes,
    keptKeys: `['${waiting}']`,
    keptIds: `['${comments.estimate}']`,
  });
  assert.deepEqual(eventIds(next.reads, "work-snapshot-changes", "event"), [
    [
      dispatch.blockerDoneLate,
      dispatch.changedAfterCut,
      dispatch.unreceivedOpened,
      dispatch.retitledAfterCut,
      dispatch.waitingShownLate,
    ].map(({ id }) => id),
  ]);
  assert.deepEqual(eventIds(next.reads, "work-comment-changes", "event"), [
    [
      dispatch.noteCreated,
      dispatch.estimateRevised,
      dispatch.noteEstimated,
      dispatch.estimateShownLate,
    ].map(({ id }) => id),
  ]);
  for (const [table, order] of Object.entries(workTables))
    assert.deepEqual(
      next.db.query(`SELECT * FROM ${table} ORDER BY ${order}`).all(),
      full.db.query(`SELECT * FROM ${table} ORDER BY ${order}`).all(),
      `${table} after the refresh that read changes differs from a refresh that kept nothing`
    );
  const snapshots = (key: string) =>
    next.db
      .query("SELECT event_id, source FROM overview_work_snapshot WHERE issue_key = ? ORDER BY at")
      .values(key);
  assert.deepEqual(
    snapshots(blocker),
    [dispatch.blockerOpened, dispatch.blockerDoneLate, dispatch.retitledAfterCut].map(({ id }) => [
      id,
      "dispatch",
    ])
  );
  assert.deepEqual(
    snapshots(waiting),
    [
      dispatch.waitingOpened,
      dispatch.linkRecorded,
      dispatch.titleEdited,
      dispatch.waitingShownLate,
    ].map(({ id }) => [id, "dispatch"])
  );
  assert.deepEqual(snapshots(unreceived), [[dispatch.unreceivedOpened.id, "dispatch"]]);
  const versions = (id: string) =>
    next.db
      .query("SELECT event_id FROM overview_work_comment WHERE id = ? ORDER BY at")
      .values(id)
      .flat();
  assert.deepEqual(
    versions(comments.estimate),
    [
      dispatch.estimate,
      dispatch.estimateEdited,
      dispatch.estimateShownLate,
      dispatch.estimateRevised,
    ].map(({ id }) => id)
  );
  assert.deepEqual(
    versions(comments.becomesEstimate),
    [dispatch.noteCreated, dispatch.noteEstimated].map(({ id }) => id)
  );
}

/**
 * The check-in of the refresh after a kept one reads the receipts since that read, and a receipt
 * written before it that the store showed only after it, with one read of the window: never the
 * reset path that reads all recorded time.
 */
export function checkNextCheckin({ next }: NextFixture) {
  assert.deepEqual(eventIds(next.reads, "checkin-history", "id"), [
    [
      dispatch.blockerDoneLate,
      dispatch.changedAfterCut,
      dispatch.unreceivedOpened,
      dispatch.retitledAfterCut,
      dispatch.waitingShownLate,
    ].map(({ id }) => id),
  ]);
  assert.deepEqual(
    next.reads
      .filter(({ name }) => name === "checkin-window")
      .map(({ params }) => params.sliceFrom),
    [String(nextCut.from)]
  );
  assert.deepEqual(eventIds(next.reads, "checkin-window", "id"), [
    [
      dispatch.afterCut,
      dispatch.receivedLate,
      dispatch.estimateRevised,
      dispatch.noteEstimated,
      dispatch.estimateShownLate,
    ].map(({ id }) => id),
  ]);
}

if (import.meta.main) {
  // A local `clickhouse` binary records the same synthetic rows without the transcript store.
  const local = process.env.CLICKHOUSE_LOCAL;
  const tq = local ? null : Bun.which("tq");
  assert(
    local || tq,
    "Set CLICKHOUSE_LOCAL to a clickhouse binary, or install tq and sign in to the transcript store, then run `bun server/surfaces/overview/sql-fixture.ts` from packages/activity to re-record recorded-sql.json."
  );
  const recording = recordSql((sql, params) =>
    local
      ? readLocalClickHouse(local, syntheticQuery(sql, params))
      : readClickHouse(tq ?? "", syntheticQuery(sql, params))
  );
  await runOverviewSqlFixture(recording.read, {
    first(fixture) {
      checkCheckin(fixture);
      checkWork(fixture);
    },
    next(fixture) {
      checkNextWork(fixture);
      checkNextCheckin(fixture);
    },
  });
  const rows = recording.recordings();
  const file = new URL("./recorded-sql.json", import.meta.url);
  await Bun.write(file, `${JSON.stringify(rows, null, 2)}\n`);
  const formatter = ["bunx", "@biomejs/biome@2.5.15", "format", "--write", file.pathname];
  const formatted = Bun.spawnSync(formatter, {
    stdout: "pipe",
    stderr: "pipe",
  });
  assert(formatted.success, `Biome could not format the recording: ${formatted.stderr.toString()}`);
  console.log(`${rows.length} synthetic ClickHouse responses recorded for the Overview.`);
}
