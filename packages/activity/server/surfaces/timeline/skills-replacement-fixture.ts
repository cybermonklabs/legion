import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { until } from "@legion/test-fixtures/wait";
import type { Subprocess } from "bun";
import type { apiRoutes } from "../../../shared/routes";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import type { BoundParameters } from "../../sources/sql-workload";
import { createReader } from "../../sources/store";
import { storeAnswer, withReplicaFixture } from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { migrations, routes } from "./index";

export const host = "fixture-main";
export const cleanHost = "fixture-clean";
export const resetHost = "fixture-reset";
export const otherHost = "fixture-other";
export const openHost = "fixture-open";
export const markerlessHost = "fixture-markerless";
export const witnessHost = "fixture-witness";
export const issue = "DEMO-1";
export const workflowIssue = "DEMO-2";
export const singleVisitIssue = "DEMO-3";
export const emptyVisitIssue = "DEMO-4";
export const resetVisitIssue = "DEMO-5";
export const openVisitIssue = "DEMO-6";
export const witnessVisitIssue = "DEMO-7";
export const experiment = "fixture-trial";
export const from = Date.parse("2025-05-01T00:30:00.000Z");
export const to = Date.parse("2025-05-01T01:30:00.000Z");
export const aprilEnd = Date.parse("2025-05-01T00:00:00.000Z");
export const aprilStart = aprilEnd - 30 * 60_000;
const observedAt = to + 30 * 60_000;
const version = observedAt * 1000;
const file = "transcript.jsonl";
const inside = from + 5_000;
const futureMonth = Date.parse("2025-06-01T00:00:00.000Z");
const hosts = [host, cleanHost, resetHost, otherHost, openHost, markerlessHost, witnessHost];

const evidenceSessions = [
  "quiet",
  "retimed",
  "earlier",
  "cross-month",
  "earlier-month",
  "latest-committed",
  "right-edge",
  "outside-month",
  "ambiguous-first",
  "partial-call",
  "pending-call",
  "undated-call",
  "undated-late",
  "reset-count",
  "loading-count",
  "offers",
  "partial-offer",
  "undated-offer",
  "no-offer",
  "ambiguous-offer",
];
const experimentRoots = ["old-root", "new-root", "paged-root", "absent-root"];
const issueRoots = ["issue-root", "issue-empty", "issue-other"];
export const pagedChildren = Array.from(
  { length: 21 },
  (_, i) => `page-child-${String(i + 1).padStart(2, "0")}`
);

const dt = "DateTime64(3, 'UTC')";
const ndt = `Nullable(${dt})`;
const mergeSettings =
  "SETTINGS max_bytes_to_merge_at_max_space_in_pool=1, max_bytes_to_merge_at_min_space_in_pool=1";
const ddl = [
  "CREATE DATABASE transcripts",
  "CREATE DATABASE events",
  `CREATE TABLE transcripts.loads (host String, batch UInt64, loaded_at ${dt}) ENGINE=ReplacingMergeTree(loaded_at) ORDER BY (host, batch)`,
  `CREATE TABLE transcripts.load_starts (host String, batch UInt64, started_at ${dt}) ENGINE=MergeTree ORDER BY (host, batch)`,
  `CREATE TABLE transcripts.sessions (host String, session_id String, batch UInt64, parent_session Nullable(String), role Nullable(String), started_at ${ndt}, ended_at ${ndt}, raw_file String) ENGINE=ReplacingMergeTree(batch) ORDER BY (session_id, host) ${mergeSettings}`,
  "CREATE TABLE transcripts.resets (host String, session_id String, raw_file String, batch UInt64, scope Nullable(String)) ENGINE=ReplacingMergeTree ORDER BY (host, batch, session_id, raw_file)",
  `CREATE TABLE transcripts.tool_calls (host String, session_id String, call_id String, batch UInt64, rev UInt64, started_at ${ndt}, ended_at ${ndt}, tool Nullable(String), command Nullable(String), is_error Nullable(Bool), exit_code Nullable(Int64), is_async Nullable(Bool), raw_file String, result_line Nullable(UInt64)) ENGINE=ReplacingMergeTree(rev) PARTITION BY toYYYYMM(ifNull(started_at,toDateTime64(0,3,'UTC'))) ORDER BY (session_id, host, call_id) ${mergeSettings}`,
  `CREATE TABLE transcripts.messages (host String, session_id String, raw_file String, raw_line UInt64, seq UInt64 DEFAULT 0, ts ${ndt}, kind String, role String, text String, text_chars Int64 DEFAULT toInt64(lengthUTF8(text)), text_source LowCardinality(String) DEFAULT 'line', tool_call_id Nullable(String), batch UInt64) ENGINE=MergeTree ORDER BY (kind, session_id, host, seq)`,
  `CREATE TABLE transcripts.system_prompts (host String, session_id String, raw_file String, entry_id String, ts ${ndt}, kind String, block_index Int32, payload String, batch UInt64) ENGINE=ReplacingMergeTree(batch) ORDER BY (host, session_id, entry_id, block_index) ${mergeSettings}`,
  `CREATE TABLE events.session_invalidations (host String, session_id String, at ${dt}) ENGINE=MergeTree ORDER BY (host, session_id)`,
  "CREATE TABLE events.session_batches (host String, batch UInt64, session_id String) ENGINE=ReplacingMergeTree ORDER BY (host, batch, session_id)",
  `CREATE TABLE events.issue_sessions (issue_key String, host String, session_id String, parent_session Nullable(String), role Nullable(String), started_at ${ndt}, is_deleted UInt8, version UInt64) ENGINE=ReplacingMergeTree(version, is_deleted) ORDER BY (issue_key, host, session_id) ${mergeSettings}`,
  `CREATE TABLE events.stage_visits_public (issue_key String, vid String, stage String, sessions Array(String), session String, started_at ${dt}, ended_at ${ndt}) ENGINE=MergeTree ORDER BY (issue_key, vid)`,
];

type Field = string | number | null | readonly string[];
function literal(value: Field): string {
  if (typeof value === "string")
    return `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
  if (typeof value === "number") return String(value);
  return value === null ? "NULL" : `[${value.map(literal).join(",")}]`;
}

function insert(table: string, rows: readonly (readonly Field[])[], columns = "") {
  return `INSERT INTO ${table}${columns} VALUES ${rows.map((row) => `(${row.map(literal).join(",")})`).join(",")}`;
}

function utc(at: number) {
  return new Date(at).toISOString().replace("T", " ").slice(0, -1);
}

function session(
  id: string,
  parent: string | null = null,
  batch = 2,
  onHost = host,
  at: number | null = inside,
  role = "runner",
  end = at === null ? to - 1 : Math.max(at + 1, to - 1)
) {
  return [onHost, id, batch, parent, role, at === null ? null : utc(at), utc(end), file] as const;
}

function call(
  id: string,
  key: string,
  at: number | null,
  batch = 2,
  rev = batch,
  onHost = host,
  guide?: string
) {
  return [
    onHost,
    id,
    key,
    batch,
    rev,
    at === null ? null : utc(at),
    guide && at !== null ? utc(at + 1) : null,
    guide ? "read" : "ordinary",
    guide ? JSON.stringify({ path: `/fixture/guides/${guide}/SKILL.md:raw` }) : null,
    guide ? 0 : null,
    null,
    guide ? 0 : null,
    file,
    guide ? 1 : null,
  ] as const;
}

function link(
  id: string,
  parent: string | null,
  offset = -1,
  deleted = 0,
  key = issue,
  onHost = host,
  at = inside,
  role = "reviewer"
) {
  return [key, onHost, id, parent, role, utc(at), deleted, version + offset] as const;
}

function prompt(
  id: string,
  entry: string,
  at: number | null,
  name: string | null,
  batch = 2,
  block = 0,
  onHost = host
) {
  const payload =
    name === null
      ? "No inventory in this block."
      : `<skills>\n${name ? `- ${name}: Example guide.` : ""}\n</skills>`;
  return [
    onHost,
    id,
    file,
    entry,
    at === null ? null : utc(at),
    "system-prompt",
    block,
    JSON.stringify(payload),
    batch,
  ] as const;
}

function visit(key: string, id: string, ids: readonly string[], at = inside) {
  return [key, `step/${id}`, "reviewer", ids, "", utc(at), null] as const;
}

const sessions = [
  ...evidenceSessions.map((id) =>
    session(
      id,
      null,
      id === "loading-count" || id === "partial-offer" ? 1 : 2,
      host,
      id === "cross-month" ? aprilStart + 1 : inside
    )
  ),
  ...experimentRoots.filter((id) => id !== "absent-root").map((id) => session(id)),
  ...issueRoots.map((id) => session(id)),
  session("moved-child", "old-root", 2, host, inside, "tester"),
  session("foreign-child", "clean-root", 2, otherHost),
  session("committed-conflict", "new-root"),
  session("out-of-window", "old-root", 2, host, to),
  ...pagedChildren.map((id) => session(id, "paged-root")),
  session("clean-root", null, 2, cleanHost),
  session("clean-pending", null, 2, cleanHost),
  session("reset-root", null, 2, resetHost),
  ...["issue-moved", "partial-tombstone", "stable-issue-child", "committed-tombstone"].map((id) =>
    session(id, "issue-root")
  ),
  session("stable-issue-grandchild", "stable-issue-child"),
  ...["workflow-moved", "workflow-kept", "workflow-mapped", "workflow-at-to"].map((id) =>
    session(id)
  ),
  session("workflow-child", "workflow-moved"),
  session("workflow-kept-child", "workflow-kept"),
  session("open-quiet", null, 2, openHost),
  session("open-populated", null, 2, openHost),
  session("open-confirmed-child", "open-populated", 2, openHost),
  session("open-conflicting-child", "open-other-parent", 2, openHost),
  session("open-kept-visit", null, 2, cleanHost),
  session("markerless-quiet", null, 2, markerlessHost),
  session("visit-older", null, 1, witnessHost),
  session("visit-replaced", null, 1, witnessHost),
];
const laterSessions = [
  session("moved-child", "new-root", 3, host, to, "pending-role"),
  session("foreign-child", "outside-root", 3, otherHost, to),
  session("workflow-moved", null, 3, host, to, "pending-role"),
  session("loading-count", null, 3, host, to),
  session("fresh-child", "old-root", 3),
  session("fresh-refusal-child", "absent-root", 3),
  session("fresh-clean-child", "clean-pending", 3, cleanHost),
  session("unrelated-open", null, 5, openHost),
  session("visit-replaced", null, 3, witnessHost, to, "pending-role"),
];
const committedCalls = [
  call("retimed", "revised", to - 1),
  call("retimed", "comparison", inside, 2, 2, host, "comparison-guide"),
  call("quiet", "revised", to - 1, 2, 2, otherHost),
  call("earlier", "revised", from - 3, 2, 2, host, "earlier-guide"),
  call("cross-month", "revised", aprilEnd - 1),
  call("earlier-month", "revised", aprilEnd - 1),
  call("latest-committed", "revised", from),
  call("right-edge", "boundary", to),
  call("partial-call", "revised", inside, 2, 2, host, "latest-guide"),
  call("partial-call", "comparison", inside + 10, 2, 2, host, "comparison-guide"),
  call("undated-call", "unplaced", null),
  call("reset-count", "unplaced", null),
  call("partial-offer", "comparison", inside, 1, 1, host, "comparison-guide"),
  ...["offers", "undated-offer"].map((id) =>
    call(id, "comparison", inside, 2, 2, host, "comparison-guide")
  ),
];
const laterCalls = [
  call("retimed", "revised", to, 3),
  call("earlier", "revised", to, 3),
  call("cross-month", "revised", to, 3),
  call("earlier-month", "revised", aprilEnd - 2, 3),
  call("outside-month", "revised", futureMonth, 4, 1),
  call("ambiguous-first", "revised", to, 3, 1),
  call("partial-call", "revised", to, 3),
  call("pending-call", "pending", inside, 3),
  call("undated-late", "revised", null, 3, 1),
  call("loading-count", "revised", to, 3, 1),
];
const oldestPartialCall = call("partial-call", "revised", from - 3, 1, 1, host, "older-guide");
const olderCommittedCall = call("latest-committed", "revised", from - 1, 1);
const retainedCalls = [olderCommittedCall, ...committedCalls];
const resultRows = [...retainedCalls, oldestPartialCall].flatMap(
  ([onHost, id, key, batch, , , ended]) =>
    ended === null
      ? []
      : [
          [
            onHost,
            id,
            file,
            1,
            ended,
            "tool_result",
            "tool",
            "# Test guide\n\nRead the selected fixture input.\n",
            key,
            batch,
          ],
        ]
);
const resets = [
  [host, "reset-count", file, 3, null],
  [resetHost, "rowless-reset", file, 3, null],
  [cleanHost, "rowless-usage", file, 3, "usage"],
];
const committedTouches = [
  ...sessions.map(([onHost, id, batch]) => [onHost, batch, id] as const),
  ...retainedCalls.map(([onHost, id, , batch]) => [onHost, batch, id] as const),
  [host, 1, "partial-call"],
  [resetHost, 2, "rowless-reset"],
  [cleanHost, 2, "rowless-usage"],
  [openHost, 2, "erased-open-child"],
  [openHost, 2, "erased-open-visit"],
  [witnessHost, 2, "visit-older"],
  [witnessHost, 2, "visit-replaced"],
];
const laterTouches = [
  ...laterCalls.map(([onHost, id, , batch]) => [onHost, batch, id] as const),
  ...laterSessions
    .filter(([, id]) => id !== "moved-child")
    .map(([onHost, id, batch]) => [onHost, batch, id] as const),
];
const visits = [
  visit(issue, "unproved-map", ["partial-tombstone", "workflow-kept"]),
  visit(workflowIssue, "main", ["workflow-moved", "workflow-kept", "workflow-mapped"]),
  visit(singleVisitIssue, "single", ["workflow-moved"]),
  visit(emptyVisitIssue, "boundary", ["workflow-at-to"], to),
  visit(resetVisitIssue, "reset", ["rowless-reset"]),
  visit(openVisitIssue, "open", ["erased-open-visit", "open-kept-visit"]),
  visit(witnessVisitIssue, "mismatched-touches", ["visit-older", "visit-replaced"]),
];
const loads = hosts.flatMap((onHost) => [
  [onHost, 1, utc(observedAt - 2)],
  [onHost, 2, utc(observedAt - 1)],
  [onHost, 3, utc(observedAt)],
  [onHost, 4, utc(observedAt + 1)],
]);
const setup = [
  ...ddl,
  insert("transcripts.loads", loads),
  insert("transcripts.load_starts", [
    ...hosts.map((onHost) => [onHost, 3, utc(observedAt - 1)]),
    [host, 4, utc(observedAt + 1)],
    [openHost, 5, utc(observedAt + 2)],
    [markerlessHost, 5, utc(observedAt + 2)],
  ]),
  insert("transcripts.sessions", sessions),
  insert("transcripts.sessions", laterSessions),
  insert("events.session_batches", [...committedTouches, ...laterTouches]),
  insert("transcripts.resets", resets),
  insert("transcripts.tool_calls", [oldestPartialCall]),
  insert("transcripts.tool_calls", [olderCommittedCall]),
  insert("transcripts.tool_calls", committedCalls),
  insert("transcripts.tool_calls", laterCalls),
  insert(
    "transcripts.messages",
    resultRows,
    " (host,session_id,raw_file,raw_line,ts,kind,role,text,tool_call_id,batch)"
  ),
  insert("transcripts.system_prompts", [
    prompt("partial-offer", "entry", from - 1, "older-offer", 1),
  ]),
  insert("transcripts.system_prompts", [
    prompt("quiet", "entry", from, ""),
    prompt("offers", "retimed", from - 1, "retimed-guide"),
    prompt("offers", "same-time", from - 2, "same-time-guide"),
    prompt("offers", "stable", inside, "other-guide"),
    prompt("offers", "boundary", to, "excluded-guide"),
    prompt("partial-offer", "entry", from - 1, "latest-offer"),
    prompt("partial-offer", "stable", inside, "other-guide"),
    prompt("undated-offer", "entry", null, "unplaced-offer"),
    prompt("open-quiet", "entry", inside, "open-guide", 2, 0, openHost),
    prompt("markerless-quiet", "entry", inside, "markerless-guide", 2, 0, markerlessHost),
  ]),
  insert("transcripts.system_prompts", [
    prompt("offers", "retimed", to, null, 3),
    prompt("offers", "same-time", from - 2, "pending-offer", 3),
    prompt("offers", "internal", to, "wrong-block", 3, -1),
    prompt("offers", "stable", inside, "foreign-offer", 3, 0, otherHost),
    prompt("partial-offer", "entry", to, null, 3),
    prompt("ambiguous-offer", "entry", to, null, 3),
  ]),
  insert("events.issue_sessions", [link("partial-tombstone", "issue-empty", -2)]),
  insert("events.issue_sessions", [link("committed-tombstone", "issue-empty", -2)]),
  insert("events.issue_sessions", [
    ...issueRoots.map((id) => link(id, null)),
    link("issue-moved", "issue-empty"),
    link("partial-tombstone", "issue-empty", -1, 1),
    link("stable-issue-child", "issue-root"),
    link("stable-issue-grandchild", "stable-issue-child"),
    link("issue-conflict", "issue-other"),
    link("issue-at-to", "issue-empty", -1, 0, issue, host, to),
    link("committed-tombstone", "issue-empty", -1, 1),
    link("pending-tombstone", "issue-empty"),
    link("issue-moved", "issue-empty", -1, 0, issue, otherHost),
    link("issue-moved", "workflow-mapped", -1, 0, workflowIssue),
    link("workflow-mapped", null, -1, 0, workflowIssue),
    link("workflow-child", "workflow-moved", -1, 0, workflowIssue),
    link("workflow-kept-child", "workflow-kept", -1, 0, workflowIssue),
    link("open-conflicting-child", "open-other-parent", -1, 0, openVisitIssue, openHost),
    link("open-confirmed-child", "open-populated", -1, 0, openVisitIssue, openHost),
  ]),
  insert("events.issue_sessions", [
    link("issue-moved", "issue-other", 0, 0, issue, host, to, "pending-role"),
    link("partial-tombstone", "issue-other", 1),
    link("pending-tombstone", "issue-empty", 0, 1),
  ]),
  insert("events.stage_visits_public", visits),
];

const censusQuery = `
SELECT version() AS clickhouseVersion,
  (SELECT groupArray((database,name,engine,sorting_key,partition_key,engine_full)) FROM system.tables
    WHERE (database,name) IN (('transcripts','tool_calls'),('transcripts','sessions'),('transcripts','system_prompts'),('events','issue_sessions'),('events','session_batches'))) AS engines,
  (SELECT groupArray((database,table,partition_id,name,toInt32(rows))) FROM system.parts WHERE active AND database IN ('transcripts','events')) AS parts,
  (SELECT arraySort(groupArray((host,session_id,call_id,toInt32(batch),toInt32(rev),toUnixTimestamp64Milli(started_at),tool,command,_partition_id,_part))) FROM transcripts.tool_calls) AS calls,
  (SELECT arraySort(groupArray((host,session_id,toInt32(batch),parent_session,role,toUnixTimestamp64Milli(started_at),_part))) FROM transcripts.sessions) AS sessions,
  (SELECT arraySort(groupArray((host,session_id,entry_id,block_index,toInt32(batch),toUnixTimestamp64Milli(ts),payload,_part))) FROM transcripts.system_prompts) AS prompts,
  (SELECT arraySort(groupArray((issue_key,host,session_id,version,is_deleted,parent_session,role,toUnixTimestamp64Milli(started_at),_part))) FROM events.issue_sessions) AS links,
  (SELECT arraySort(groupUniqArray((host,session_id,toInt32(batch)))) FROM events.session_batches) AS touches,
  (SELECT arraySort(groupArray((host,toInt32(batch),toUnixTimestamp64Milli(loaded_at)))) FROM transcripts.loads) AS loads,
  (SELECT arraySort(groupArray((host,toInt32(batch),toUnixTimestamp64Milli(started_at)))) FROM transcripts.load_starts) AS starts,
  (SELECT type FROM system.columns WHERE database='transcripts' AND table='tool_calls' AND name='started_at') AS callTimeType,
  (SELECT arraySort(groupArray((host,session_id,toInt32(batch),scope))) FROM transcripts.resets) AS resets,
  (SELECT arraySort(groupArray((issue_key,vid,sessions,toUnixTimestamp64Milli(started_at)))) FROM events.stage_visits_public) AS visits`;

type NativeRow = (string | number | null | string[])[];
export type Census = {
  clickhouseVersion: string;
  callTimeType: string;
  engines: NativeRow[];
  parts: NativeRow[];
  calls: NativeRow[];
  sessions: NativeRow[];
  prompts: NativeRow[];
  links: NativeRow[];
  touches: NativeRow[];
  loads: NativeRow[];
  starts: NativeRow[];
  resets: NativeRow[];
  visits: NativeRow[];
};

function serverConfig(root: string, port: number, name: string) {
  return `<clickhouse>
  <logger><level>warning</level><log>${root}/server.log</log><errorlog>${root}/error.log</errorlog><console>0</console></logger>
  <display_name>${name}</display_name>
  <listen_host>127.0.0.1</listen_host>
  <http_port>${port}</http_port>
  <path>${root}/data/</path>
  <tmp_path>${root}/tmp/</tmp_path>
  <user_files_path>${root}/user_files/</user_files_path>
  <timezone>UTC</timezone>
  <!-- The container's cgroup holds other work: track this server's own memory. -->
  <memory_worker_use_cgroup>0</memory_worker_use_cgroup>
  <max_thread_pool_free_size>32</max_thread_pool_free_size>
  <!-- Parts merge only when a row runs OPTIMIZE, so each row sees the parts its statements made. -->
  <merge_tree>
    <max_bytes_to_merge_at_max_space_in_pool>1</max_bytes_to_merge_at_max_space_in_pool>
    <max_bytes_to_merge_at_min_space_in_pool>1</max_bytes_to_merge_at_min_space_in_pool>
  </merge_tree>
  <profiles><default><max_threads>2</max_threads></default></profiles>
  <users><default><password></password><networks><ip>127.0.0.1</ip></networks><profile>default</profile><quota>default</quota></default></users>
  <quotas><default/></quotas>
</clickhouse>`;
}

function freePort() {
  const listener = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
  const { port } = listener;
  listener.stop(true);
  return port;
}

// The server runs under this shell: its first argument is the server's data directory, the rest
// is the server command. The shell ignores SIGTERM, which Bun sends to every live child of the test
// process when a row times out, so the server outlives that row. A watcher reads the shell's
// stdin, which only the test process holds open: when that process ends, even by SIGKILL, or
// `stop` closes it, the read ends and the watcher kills the server. The shell exits with the
// server's exit code, and removes the server's data when the server was killed.
const supervisor = `root=$1; shift
trap '' TERM
exec 3<&0
(trap - TERM; exec "$@") <&- 3<&- </dev/null >"$root/stdout.log" 2>"$root/stderr.log" &
server=$!
(while read -r _; do :; done; kill -KILL "$server" 2>/dev/null) <&3 3<&- &
watcher=$!
exec 3<&-
wait "$server"
code=$?
kill -KILL "$watcher" 2>/dev/null
if [ "$code" -eq 137 ]; then rm -rf -- "$root"; fi
exit "$code"`;

type Launch = { root: string; child: Subprocess<"pipe", "ignore", "ignore">; url: string };
type LaunchState = { stopped: boolean; child?: Subprocess<"pipe", "ignore", "ignore"> };

function running(child: Subprocess) {
  return child.exitCode === null && child.signalCode === null;
}

function tail(root: string, name: string) {
  try {
    return readFileSync(join(root, name), "utf8").slice(-2_000).trim();
  } catch {
    return "";
  }
}

/** Start a ClickHouse server on a free loopback port, with its data in a new tmpfs directory. */
async function launch(binary: string, state: LaunchState): Promise<Launch> {
  const root = mkdtempSync(join(memoryRoot(), "activity-skills-clickhouse-"));
  const exits: string[] = [];
  try {
    // Another process can take the free port before the server binds it: start again on a new one.
    for (let attempt = 1; attempt <= 3 && !state.stopped; attempt++) {
      const port = freePort();
      // The server answers with this name, so a foreign listener on the port is not taken for it.
      const name = `activity-skills-${randomUUID()}`;
      writeFileSync(join(root, "config.xml"), serverConfig(root, port, name));
      const child = Bun.spawn(
        ["sh", "-c", supervisor, "sh", root, binary, "server", "--config-file=config.xml"],
        {
          cwd: root,
          env: { ...process.env, CLICKHOUSE_WATCHDOG_ENABLE: "0" },
          stdio: ["pipe", "ignore", "ignore"],
        }
      );
      state.child = child;
      const url = `http://127.0.0.1:${port}/`;
      const outcome = await until<"answers" | "exited" | "stopped" | false>(
        `the ClickHouse server on port ${port} answers as ${name}`,
        () => {
          if (state.stopped) return "stopped";
          if (!running(child)) return "exited";
          return fetch(`${url}?query=${encodeURIComponent("SELECT displayName()")}`, {
            signal: AbortSignal.timeout(1_000),
          })
            .then(async (answer) =>
              answer.ok && (await answer.text()).trim() === name ? "answers" : false
            )
            .catch(() => false as const);
        }
      );
      if (outcome === "answers") return { root, child, url };
      exits.push(outcome === "exited" ? `exit ${child.exitCode ?? child.signalCode}` : outcome);
    }
    throw new Error(`The ClickHouse server did not start (${exits.join(", ") || "stopped"})`);
  } catch (error) {
    state.child?.stdin.end();
    await state.child?.exited;
    const logs = [
      ["stderr", tail(root, "stderr.log")],
      ["error log", tail(root, "error.log")],
    ]
      .filter(([, text]) => text)
      .map(([source, text]) => `${source}:\n${text}`);
    rmSync(root, { recursive: true, force: true });
    throw new Error([String(error instanceof Error ? error.message : error), ...logs].join("\n"), {
      cause: error,
    });
  }
}

/** One ClickHouse server that a file's native rows share, with its data on tmpfs. */
export type NativeServer = {
  /** Resolves to the server's URL once it answers, or rejects with its output and error log. */
  readonly ready: Promise<string>;
  /** Starts a new server when the current one has exited, for example killed by a crash. */
  revive(): Promise<void>;
  /** Runs one statement and returns its output. */
  query(sql: string, params?: BoundParameters): Promise<string>;
  /** Kills the server and removes its data. */
  stop(): Promise<void>;
  /** The native fixture that holds the server's databases. */
  holder?: object;
};

/** Start the file's ClickHouse server. */
export function startNativeServer(binary: string): NativeServer {
  let state: LaunchState = { stopped: false };
  let current = launch(binary, state);
  // A start that `stop` ends may have no waiter left; its rejection is expected then.
  current.catch(() => undefined);
  async function end(launching: Promise<Launch>, of: LaunchState) {
    of.stopped = true;
    of.child?.stdin.end();
    const started = await launching.catch(() => undefined);
    if (started === undefined) return;
    await started.child.exited;
    rmSync(started.root, { recursive: true, force: true });
  }
  return {
    get ready() {
      return current.then(({ url }) => url);
    },
    async revive() {
      const started = await current.catch(() => undefined);
      if (started !== undefined && running(started.child)) return;
      assert(!state.stopped, "The ClickHouse server was stopped");
      await end(current, state);
      state = { stopped: false };
      current = launch(binary, state);
      current.catch(() => undefined);
      await current;
    },
    async query(sql: string, params: BoundParameters = []) {
      const { child, url: base } = await current;
      const url = new URL(base);
      url.searchParams.set("wait_end_of_query", "1");
      for (const [name, value] of params) url.searchParams.set(`param_${name}`, value);
      let response: Response;
      try {
        response = await fetch(url, {
          method: "POST",
          body: sql,
          signal: AbortSignal.timeout(15_000),
        });
      } catch (error) {
        const server = running(child)
          ? "the server is running"
          : `the server exited (${child.exitCode ?? child.signalCode})`;
        throw new Error(`ClickHouse request failed for ${sql} (${server}): ${String(error)}`, {
          cause: error,
        });
      }
      const text = await response.text();
      assert.equal(response.status, 200, `ClickHouse failed for ${sql}\n${text}`);
      return text;
    },
    async stop() {
      await end(current, state);
    },
  };
}

const resetDatabases = [
  "DROP DATABASE IF EXISTS transcripts SYNC",
  "DROP DATABASE IF EXISTS events SYNC",
];

/**
 * Give one row the server's `transcripts` and `events` databases, built again from the setup.
 * The same parts persist across the row's statements. A later row's fixture takes them over.
 */
export function nativeFixture(server: NativeServer) {
  const fixture = {};
  function run(sql: string, params: BoundParameters = []) {
    assert.equal(server.holder, fixture, "A later row holds the ClickHouse databases");
    return server.query(sql, params);
  }
  async function runAll(statements: readonly string[]) {
    for (const sql of statements) await run(sql);
  }
  async function census(): Promise<Census> {
    return JSON.parse(await run(`${censusQuery} FORMAT JSONEachRow`));
  }
  return {
    async prepare() {
      server.holder = fixture;
      // A new server when the current one has exited, so one row's loss does not fail the rest.
      await server.revive();
      await runAll([...resetDatabases, ...setup]);
    },
    read: (sql: string, params: BoundParameters) => run(`${sql} FORMAT JSONEachRow`, params),
    census,
    async addVisit(key: string, id: string) {
      await run(insert("events.stage_visits_public", [visit(key, id, [id])]));
    },
    async addIssueLink(key: string, id: string) {
      await run(insert("events.issue_sessions", [link(id, null, -1, 0, key)]));
    },
    async addTranscript(
      id: string,
      batch: number,
      timing: { start: number | null; end: number } = { start: inside, end: to - 1 }
    ) {
      await runAll([
        insert("transcripts.sessions", [
          session(id, null, batch, host, timing.start, "runner", timing.end),
        ]),
        insert("events.session_batches", [[host, batch, id]]),
      ]);
    },
    async startLoad(onHost: string, batch: number) {
      await run(insert("transcripts.load_starts", [[onHost, batch, utc(observedAt + 2)]]));
    },
    async finishLoad(onHost: string, batch: number) {
      await run(insert("transcripts.loads", [[onHost, batch, utc(observedAt + 3)]]));
    },
    async compact(before: Census) {
      const callPart = before.calls
        .find(([h, id, , batch]) => h === host && id === "partial-call" && batch === 1)
        ?.at(-1);
      const promptPart = before.prompts
        .find(([h, id, , , batch]) => h === host && id === "partial-offer" && batch === 1)
        ?.at(-1);
      const linkPart = before.links
        .find(
          ([key, h, id, v]) =>
            key === issue && h === host && id === "partial-tombstone" && Number(v) === version - 2
        )
        ?.at(-1);
      assert(
        typeof callPart === "string" &&
          typeof promptPart === "string" &&
          typeof linkPart === "string",
        "Oldest parts must exist before detaching"
      );
      const detach = [
        ["transcripts.tool_calls", callPart],
        ["transcripts.system_prompts", promptPart],
        ["events.issue_sessions", linkPart],
      ] as const;
      const statements = [
        ...detach.map(([table, part]) => `ALTER TABLE ${table} DETACH PART ${literal(part)}`),
        ...[" PARTITION 202504", " PARTITION 202505"].map(
          (partition) =>
            `OPTIMIZE TABLE transcripts.tool_calls${partition} FINAL SETTINGS optimize_throw_if_noop=1`
        ),
        ...["transcripts.sessions", "transcripts.system_prompts", "events.issue_sessions"].map(
          (table) => `OPTIMIZE TABLE ${table} FINAL SETTINGS optimize_throw_if_noop=1`
        ),
        ...detach.map(([table, part]) => `ALTER TABLE ${table} ATTACH PART ${literal(part)}`),
      ];
      await runAll(statements);
      return statements.map((sql) => ({ sql, exitCode: 0 }));
    },
    /** Release the databases. The next row's `prepare` drops them. */
    close() {
      if (server.holder === fixture) server.holder = undefined;
    },
  };
}

const timelineMemberships = [
  ...[...evidenceSessions, ...issueRoots].map((sessionId) => ({
    issueKey: issue,
    host,
    sessionId,
  })),
  { issueKey: workflowIssue, host, sessionId: "workflow-mapped" },
  { issueKey: openVisitIssue, host: openHost, sessionId: "open-quiet" },
  { issueKey: openVisitIssue, host: openHost, sessionId: "open-populated" },
  { issueKey: openVisitIssue, host: markerlessHost, sessionId: "markerless-quiet" },
];
const experimentMemberships = [
  ...[...evidenceSessions, ...experimentRoots].map((sessionId) => ({ host, sessionId })),
  { host: cleanHost, sessionId: "clean-root" },
  { host: cleanHost, sessionId: "clean-pending" },
  { host: resetHost, sessionId: "reset-root" },
  { host: openHost, sessionId: "open-quiet" },
];
const span = { startedAt: aprilStart + 1, endedAt: to - 1, title: null, role: "runner" };
const sources: Sources = {
  async *issues() {
    for (const key of [
      issue,
      workflowIssue,
      singleVisitIssue,
      emptyVisitIssue,
      resetVisitIssue,
      openVisitIssue,
      witnessVisitIssue,
    ])
      yield { key, project: "DEMO", title: "Synthetic case", status: "open", ancestors: [] };
  },
  async *memberships() {
    for (const row of timelineMemberships) yield { ...span, ...row, evidence: ["title"] };
  },
  experimentHosts: { modern: host, legacy: null },
  async *experiments() {
    for (const row of experimentMemberships)
      yield { ...span, ...row, experimentId: experiment, evidence: "experiment_path" };
  },
  async *transcriptSpans() {
    const members = new Map(
      [...experimentMemberships, ...timelineMemberships].map(
        (row) => [JSON.stringify([row.host, row.sessionId]), row] as const
      )
    );
    for (const { host, sessionId } of members.values())
      yield { host, sessionId, from: span.startedAt, to: span.endedAt };
  },
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async transcript() {
    return [];
  },
  async coverage() {
    return hosts.map((onHost) => ({
      source: "transcripts",
      host: onHost,
      through: to,
      state: "complete",
      detail: null,
    }));
  },
};

export type Selector = Record<string, string>;
export type Route =
  | typeof apiRoutes.timelineSkills
  | typeof apiRoutes.timelineSkillSubagents
  | typeof apiRoutes.timelineWorkflowSkillSessions;
export type ReadSql = (sql: string, params: BoundParameters) => string | Promise<string>;
export type RouteFixture = {
  generation: string;
  /** Answer the store's later reads from `next`. */
  use(next: ReadSql): void;
  get(
    route: Route,
    selector?: Selector
  ): Promise<{ path: string; status: number; text: string; body: unknown }>;
  close(): Promise<void>;
};

/** Keep one published Timeline generation while changing only its local store snapshot. */
export async function routeFixture(
  initialRead: ReadSql,
  coverage = sources.coverage
): Promise<RouteFixture> {
  const model = openModel(":memory:", migrations);
  let read = initialRead;
  let failure: unknown;
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: withReplicaFixture(
      async (request) => {
        try {
          const form = await request.formData();
          const sql = form.get("query");
          assert(typeof sql === "string", "Missing SQL");
          form.delete("query");
          const params = Array.from(form, ([key, value]): [string, string] => {
            assert(key.startsWith("param_") && typeof value === "string", "Invalid SQL binding");
            return [key.slice(6), value];
          });
          assert.equal(
            new Set(params.map(([name]) => name)).size,
            params.length,
            "Duplicate SQL binding"
          );
          return storeAnswer(await read(sql.replaceAll("\r\n", "\n"), params));
        } catch (error) {
          failure ??= error;
          return new Response(null, { status: 422 });
        }
      },
      ["transcripts.system_prompts"]
    ),
  });
  let stopActivity: (() => Promise<void>) | undefined;
  try {
    const generation = await model.refresh(
      { ...sources, coverage },
      { from: aprilStart, to, observedAt },
      AbortSignal.timeout(10_000)
    );
    const reader = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href });
    const handler = createHandler(routes({ model, sources, store: reader }), {
      deadlineMs: 12_000,
    });
    const activity = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: handler });
    stopActivity = async () => {
      await activity.stop(true);
    };
    return {
      generation: generation.id,
      use(next: ReadSql) {
        read = next;
      },
      async get(route: Route, selector: Selector = {}) {
        assert.equal(model.current()?.id, generation.id, "The fixture generation changed");
        const query = new URLSearchParams({
          from: new Date(from).toISOString(),
          to: new Date(to).toISOString(),
          generation: generation.id,
          ...selector,
        });
        const path = `${route}?${query}`;
        const response = await fetch(new URL(path, activity.url), {
          headers: { "Tailscale-User-Login": "fixture@example.invalid" },
        });
        const text = await response.text();
        if (failure !== undefined) {
          const cause = failure;
          failure = undefined;
          throw cause;
        }
        assert.equal(model.current()?.id, generation.id, "The fixture generation changed");
        assert(response.status < 500, `${path} answered ${response.status}: ${text}`);
        return { path, status: response.status, text, body: JSON.parse(text) as unknown };
      },
      async close() {
        await activity.stop(true);
        await store.stop(true);
        model.close();
      },
    };
  } catch (error) {
    await stopActivity?.();
    await store.stop(true);
    model.close();
    throw error;
  }
}
