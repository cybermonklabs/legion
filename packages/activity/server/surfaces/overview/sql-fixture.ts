import { Database } from "bun:sqlite";
import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { iso } from "../../selection";
import { type BoundParameters, recordSql } from "../../sources/sql-workload";
import { createReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { checkinHistorySql, checkinWindowSql, windowSliceMs } from "./checkin/storage";
import { type DiscoveryLead, type DiscoveryScan, discoveryCheckSchema } from "./discovery/contract";
import { costInputQuery, discoveryQueries } from "./discovery/queries";
import { runDiscovery } from "./discovery/scan";
import { latestLeads, latestScan } from "./discovery/storage";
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
const lateLink = "DEMO-4";
const endedTie = "DEMO-5";
const person = "person@example.com";
const agent = uuid(0x100);
const otherAgent = uuid(0x101);
const commit = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const deployedAt = at("08:30:00.000");
const run = "9007199254740993";
const nearRun = "9007199254740995";
const asks = { open: uuid(1), answered: uuid(2), recent: uuid(3), closed: uuid(4) };
const comments = {
  inAsk: uuid(0x11),
  estimate: uuid(0x12),
  early: uuid(0x13),
  afterCut: uuid(0x14),
  late: uuid(0x15),
  unproven: uuid(0x16),
};
const sessions = {
  free: uuid(0x21),
  tied: uuid(0x22),
  child: uuid(0x23),
  parent: uuid(0x24),
  costUp: uuid(0x25),
  costFlat: uuid(0x26),
  costLate: uuid(0x27),
};
const senders = { early: uuid(0x31), later: uuid(0x32) };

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

const firstReview = at("13:00:00.000");
const reviewEvery = 600_000;
const firstReviewId = 4201;
const lastReviewId = firstReviewId + 7;
const reviews: [number, string, number, number][] = [
  ...Array.from({ length: 8 }, (_, i): [number, string, number, number] => {
    const submitted = firstReview + i * reviewEvery;
    return [42, `${firstReviewId + i}`, submitted, submitted + 1_000];
  }),
  [42, `${lastReviewId}`, firstReview + 7 * reviewEvery, firstReview + 7 * reviewEvery + 3_600_000],
  ...Array.from({ length: 7 }, (_, i): [number, string, number, number] => {
    const submitted = firstReview + i * reviewEvery;
    return [43, `${4301 + i}`, submitted, submitted + 1_000];
  }),
];

const attempts: [string, number, string, number, number][] = [
  [run, 1, "completed", at("12:00:00.000"), at("12:20:00.000")],
  [run, 2, "in_progress", at("14:00:00.000"), at("14:00:05.000")],
  [nearRun, 1, "completed", at("15:00:00.000"), at("15:10:00.000")],
  [nearRun, 2, "in_progress", at("15:40:00.000"), at("15:40:05.000")],
];

const usage: [string, string, number, number, string, number | null, number][] = [
  [sessions.costUp, "farm-1", 1, at("10:10:00.000"), "resp-1", 1.5, 1],
  [sessions.costUp, "farm-1", 2, at("10:40:00.000"), "resp-2", 0.5, 1],
  [sessions.costUp, "farm-1", 3, at("11:10:00.000"), "resp-3", 6, 1],
  [sessions.costUp, "farm-1", 4, at("11:40:00.000"), "resp-4", 6, 1],
  [sessions.costUp, "farm-1", 4, at("11:40:00.000"), "resp-4", 6, 3],
  [sessions.costUp, "farm-1", 5, at("11:50:00.000"), "resp-5", null, 1],
  [sessions.costFlat, "farm-1", 1, at("10:20:00.000"), "resp-6", 5, 1],
  [sessions.costFlat, "farm-1", 2, at("11:20:00.000"), "resp-7", 12, 1],
  [sessions.costLate, "farm-1", 1, at("11:30:00.000"), "resp-8", 50, 2],
];

const laterBucket = at("16:00:00.000");
const floods = [
  {
    sender: senders.early,
    start: at("21:01:00.000", "2026-12-22"),
    every: 2_000,
    messages: 203,
    recipients: 21,
    hosts: 2,
  },
  {
    sender: senders.later,
    start: laterBucket + 30_000,
    every: 3_000,
    messages: 200,
    recipients: 20,
    hosts: 3,
    owner: waiting,
    headers: ["to-first", "subagent"] as const,
  },
  {
    sender: senders.later,
    start: laterBucket + 930_000,
    every: 3_000,
    messages: 60,
    recipients: 20,
    hosts: 3,
    owner: waiting,
  },
];
const envoy = (
  sender: string,
  owner?: string,
  header: "from-first" | "to-first" | "subagent" = "from-first"
) =>
  [
    "envoy:",
    ...(header === "to-first" ? [`  to: you (${uuid(0x1000)})`] : []),
    `  from: ${header === "subagent" ? `subagent~x~${sender} (example service)` : sender}`,
    ...(owner ? [`  owner: ${owner}`] : []),
    "",
    "Example message.",
  ].join("\n");
const messages: [string, string, number, string][] = [
  ...Array.from({ length: 5 }, (_, i): [string, string, number, string] => [
    uuid(0x1000 + i),
    "farm-1",
    cut.from - 20_000 + i * 1_000,
    envoy(senders.early),
  ]),
  ...floods.flatMap(
    ({ sender, start, every, messages: count, recipients, hosts, owner, headers = [] }) =>
      Array.from({ length: count }, (_, i): [string, string, number, string] => {
        const recipient = i % recipients;
        return [
          uuid(0x1000 + recipient),
          `farm-${(recipient % hosts) + 1}`,
          start + i * every,
          envoy(sender, owner, headers[i]),
        ];
      })
  ),
];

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
  "events.person_waits_public": relation(
    `project LowCardinality(String), issue_key String, ask_id String, from_at ${utc()}, open UInt8`,
    [
      ["DEMO", waiting, asks.answered, time(at("12:00:00.000")), 1],
      ["DEMO", waiting, asks.recent, time(at("20:00:00.000")), 1],
      ["DEMO", waiting, asks.closed, time(at("12:00:00.000")), 0],
    ]
  ),
  "events.github_deliveries_public": relation(
    `repository String, number UInt64, kind LowCardinality(String), action LowCardinality(String), received_at ${utc()}, payload String`,
    reviews.map(([number, id, submitted, received]) => [
      repo,
      number,
      "review",
      "submitted",
      time(received),
      JSON.stringify({
        action: "submitted",
        author: "fixture-reviewer[bot]",
        kind: "review",
        number: String(number),
        repo,
        review_id: id,
        state: "commented",
        submitted_at: seconds(submitted),
      }),
    ])
  ),
  "events.issue_pull_requests_public": relation(
    `project LowCardinality(String), issue_key String, repo LowCardinality(String), number UInt64, opened_at Nullable(${utc()})`,
    [
      ["DEMO", blocker, repo, 42, time(at("10:00:00.000", "2026-12-20"))],
      ["DEMO", lateLink, repo, 42, time(at("21:10:00.000"))],
      ["DEMO", waiting, repo, 44, time(at("10:00:00.000", "2026-12-21"))],
    ]
  ),
  "events.ci_runs_public": relation(
    `repository String, run_id UInt64, run_attempt UInt32, status LowCardinality(String), head_sha String, pull_requests Array(UInt64), run_started_at Nullable(${utc()}), updated_at Nullable(${utc()}), received_at ${utc()}, written_at ${utc()}`,
    attempts.map(([id, attempt, status, started, updated]) => [
      repo,
      BigInt(id),
      attempt,
      status,
      "a1b2c3",
      [44],
      time(started),
      time(updated),
      time(updated + 1_000),
      time(updated + 1_500),
    ])
  ),
  "events.issue_sessions FINAL": relation(
    `issue_key String, host LowCardinality(String), session_id String, parent_session String, started_at ${utc(9)}, ended_at Nullable(${utc(9)}), is_deleted UInt8`,
    [
      [waiting, "farm-2", sessions.tied, "", time(at("06:00:00.000")), null, 0],
      [waiting, "farm-2", sessions.parent, "", time(at("05:00:00.000")), null, 0],
      [waiting, "farm-1", sessions.costUp, "", time(at("09:00:00.000")), null, 0],
      [
        endedTie,
        "farm-1",
        sessions.costUp,
        "",
        time(at("09:00:00.000")),
        time(at("10:30:00.000")),
        0,
      ],
    ]
  ),
  "transcripts.sessions_latest": relation(
    `session_id String, host LowCardinality(String), title Nullable(String), parent_session Nullable(String), cwd Nullable(String), started_at Nullable(${utc()}), ended_at Nullable(${utc()}), n_lines Int64, batch Int32`,
    [
      [
        sessions.free,
        "farm-2",
        "Example research",
        null,
        "/work/example",
        time(at("06:00:00.000")),
        time(at("10:00:00.000")),
        800,
        1,
      ],
      [
        sessions.tied,
        "farm-2",
        "Example tied work",
        null,
        "/work/example",
        time(at("06:00:00.000")),
        time(at("10:30:00.000")),
        900,
        1,
      ],
      [
        sessions.child,
        "farm-2",
        "Example subagent",
        sessions.parent,
        "/work/example",
        time(at("06:00:00.000")),
        time(at("11:00:00.000")),
        1_000,
        1,
      ],
    ]
  ),
  "transcripts.loads FINAL": relation(
    `host LowCardinality(String), batch Int32, loaded_at ${utc()}`,
    [
      ["farm-1", 1, time(at("20:00:00.000"))],
      ["farm-1", 2, time(at("21:10:00.000"))],
      ["farm-1", 3, time(at("20:30:00.000"))],
      ["farm-2", 1, time(at("20:00:00.000"))],
      ["farm-3", 1, time(at("20:00:00.000"))],
    ]
  ),
  "transcripts.usage": relation(
    `session_id String, host LowCardinality(String), seq Int64, ts Nullable(${utc()}), role LowCardinality(String), response_id Nullable(String), response_id_kind LowCardinality(Nullable(String)), cost_usd Nullable(Float64), raw_line Int64, batch Int32`,
    usage.map(([sessionId, host, seq, ts, response, cost, batch]) => [
      sessionId,
      host,
      seq,
      time(ts),
      "assistant",
      response,
      "provider",
      cost,
      seq,
      batch,
    ])
  ),
  "transcripts.messages": relation(
    `session_id String, host LowCardinality(String), ts Nullable(${utc()}), role LowCardinality(String), kind LowCardinality(String), text String, batch Int32`,
    messages.map(([sessionId, host, ts, text]) => [
      sessionId,
      host,
      time(ts),
      "user",
      "user",
      text,
      1,
    ])
  ),
};

const sourceNames = new Map<string, string>([
  [checkinHistorySql, "checkin-history"],
  [checkinWindowSql, "checkin-window"],
  [workSnapshotsSql, "work-snapshots"],
  [workCommentsSql, "work-comments"],
  [costInputQuery, "estimated-cost-input"],
  ...Object.entries(discoveryQueries).map(([check, sql]): [string, string] => [sql, check]),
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
 * after the observation cutoff and a comment before the retained window, an estimate in an open
 * ask's thread and one by an unproven author, a span tied to an issue and one whose parent is, an
 * answer whose wait closed and one too recent, a pull request with seven reviews, a retry within
 * the hour, a cost rise under four times, an Envoy burst under 200 messages, a link opened after
 * the cutoff, and a load the store had not finished at the cutoff.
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
  /** The generation the refresh published and the Discovery scan read. */
  generation: string;
  /** Each store read in the order sent, by source query, with its bound parameters. */
  reads: { name: string; params: Record<string, string> }[];
  /** The saved Discovery scan, with a receipt for each check. */
  scan: DiscoveryScan;
  /** The leads the scan saved, in scan order. */
  leads: DiscoveryLead[];
}

/**
 * Serve `read` as the store, publish one refresh of the Overview's check-in and work records
 * through the real reader and writer, run a Discovery scan of that generation with its candidate
 * database in `directory`, and give the results to `use`.
 */
export async function runOverviewSqlFixture<T>(
  read: ReadSql,
  directory: string,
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
    const { id } = await model.refresh(sources, cut, AbortSignal.timeout(120_000));
    if (error !== undefined) throw error;
    const candidates = join(directory, "discovery.sqlite");
    await runDiscovery({
      model,
      dbPath: candidates,
      store,
      dispatchOrigin: "https://dispatch.example.com",
    });
    if (error !== undefined) throw error;
    using saved = new Database(candidates, { readonly: true });
    const scan = latestScan(saved);
    assert(scan, "The Discovery scan saved no scan.");
    return await use({ db: model.db, generation: id, reads, scan, leads: latestLeads(saved) });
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

const mentions = (text: string, value: string) =>
  new RegExp(`(?<![\\d.])${value.replaceAll(".", "\\.")}(?!\\d|\\.\\d)`).test(text);
const listed = (value: string | undefined) =>
  [...(value ?? "").matchAll(/'([^']*)'/g)].map(([, item]) => item);

/**
 * The cost input and each Discovery check's leads in one scan: the issue and parent-session ties
 * drop spans, a wait answered too recently or closed is no lead, the estimate rises four times over
 * deduplicated responses, a retry an hour after its attempt ended is a gap, and two message floods
 * are leads, the first dated at the scan's start because its quarter hour starts before it.
 * The second flood has exactly 200 messages, and two of them name the sender after a `to:` line
 * and as a `subagent~…~<uuid>` address, so it is a lead only when both forms are read.
 */
export function checkDiscovery({ scan, leads, reads, generation }: OverviewFixture) {
  assert.equal(scan.generation, generation);
  assert.equal(scan.from, iso(cut.from));
  assert.deepEqual(
    scan.checks.map(({ check }) => check).sort(),
    [...discoveryCheckSchema.options].sort()
  );
  for (const receipt of scan.checks) {
    assert.equal(receipt.error, null, `${receipt.check}: ${receipt.error}`);
    assert.equal(receipt.capped, false);
    assert.equal(receipt.hits, leads.filter(({ check }) => check === receipt.check).length);
  }
  assert.equal(
    scan.checks.find(({ check }) => check === "unlinked-session")?.membershipGeneration,
    generation
  );
  const costRead = reads.find(({ name }) => name === "estimated-cost");
  assert.deepEqual(
    listed(costRead?.params.hosts).map((host, index) => [
      host,
      listed(costRead?.params.sessions)[index],
    ]),
    [
      ["farm-1", sessions.costUp],
      ["farm-1", sessions.costFlat],
    ]
  );
  const found = (wanted: DiscoveryLead["check"]) =>
    leads
      .filter(({ check }) => check === wanted)
      .map(({ subject, occurredAt, host, sessionId, issueKeys, elapsedSeconds }) => ({
        subject: JSON.parse(subject ?? "null") as unknown,
        occurredAt,
        host,
        sessionId,
        issueKeys,
        elapsedSeconds,
      }));
  const lead = (
    subject: unknown[],
    occurredAt: number,
    fields: { host?: string; sessionId?: string; issueKeys?: string[]; elapsedSeconds?: number }
  ) => ({
    subject,
    occurredAt: iso(occurredAt),
    host: fields.host ?? null,
    sessionId: fields.sessionId ?? null,
    issueKeys: fields.issueKeys ?? [],
    elapsedSeconds: fields.elapsedSeconds ?? null,
  });
  assert.deepEqual(found("unlinked-session"), [
    lead(["farm-2", sessions.free], at("10:00:00.000"), {
      host: "farm-2",
      sessionId: sessions.free,
      elapsedSeconds: 4 * 3_600,
    }),
  ]);
  assert.deepEqual(found("answered-wait"), [
    lead([waiting, asks.answered], dispatch.answered.issued, {
      issueKeys: [waiting],
      elapsedSeconds: (cut.to - dispatch.answered.issued) / 1000,
    }),
  ]);
  const lastReview = firstReview + 7 * reviewEvery;
  assert.deepEqual(found("review-receipts"), [
    lead([repo, 42], lastReview, { issueKeys: [blocker] }),
  ]);
  const reviewLead = leads.find(({ check }) => check === "review-receipts");
  assert(reviewLead && mentions(reviewLead.text, "8"));
  const [firstLink, lastLink] = reviewLead.evidence.map(({ href }) => href);
  assert(firstLink && mentions(firstLink, String(firstReviewId)));
  assert(lastLink && mentions(lastLink, String(lastReviewId)));
  assert.deepEqual(found("estimated-cost"), [
    lead(["farm-1", sessions.costUp], at("11:50:00.000"), {
      host: "farm-1",
      sessionId: sessions.costUp,
      issueKeys: [waiting],
    }),
  ]);
  const costLead = leads.find(({ check }) => check === "estimated-cost");
  assert(costLead && ["2.00", "12.00", "1"].every((value) => mentions(costLead.text, value)));
  assert.deepEqual(found("check-gap"), [
    lead([repo, run], at("14:00:00.000"), {
      issueKeys: [waiting],
      elapsedSeconds: (at("14:00:00.000") - at("12:20:00.000")) / 1000,
    }),
  ]);
  const [early, later] = floods;
  assert(early && later);
  assert.deepEqual(found("message-flood"), [
    lead([early.sender], cut.from, {
      elapsedSeconds: ((early.messages - 1) * early.every) / 1000,
    }),
    lead([later.sender], laterBucket, {
      issueKeys: [waiting],
      elapsedSeconds: ((later.messages - 1) * later.every) / 1000,
    }),
  ]);
  const texts = leads.filter(({ check }) => check === "message-flood").map(({ text }) => text);
  [early, later].forEach(({ messages, recipients, hosts }, index) => {
    const text = texts[index] ?? "";
    assert(
      [messages, recipients, hosts].every((count) => mentions(text, String(count))),
      text
    );
  });
}

if (import.meta.main) {
  const tq = Bun.which("tq");
  assert(
    tq,
    "Install tq and sign in to the transcript store, then run `bun server/surfaces/overview/sql-fixture.ts` from packages/activity to re-record recorded-sql.json."
  );
  const recording = recordSql((sql, params) => readClickHouse(tq, syntheticQuery(sql, params)));
  const directory = mkdtempSync(join(tmpdir(), "overview-sql-"));
  try {
    await runOverviewSqlFixture(recording.read, directory, (fixture) => {
      checkCheckin(fixture);
      checkWork(fixture);
      checkDiscovery(fixture);
    });
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
  const rows = recording.recordings();
  await Bun.write(
    new URL("./recorded-sql.json", import.meta.url),
    `${JSON.stringify(rows, null, 2)}\n`
  );
  console.log(`${rows.length} synthetic ClickHouse responses recorded for the Overview.`);
}
