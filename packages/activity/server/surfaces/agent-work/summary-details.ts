import type { Database } from "bun:sqlite";
import type { Bindings } from "../../selection";
import type { WorkSummary } from "./contract";

type Command = WorkSummary["commands"][number];
type LaunchUsage = NonNullable<WorkSummary["subagentUsage"]>;
type CompactionUsage = NonNullable<WorkSummary["compactionUsage"]>;
type UsageRow = Omit<LaunchUsage, "top"> & { total: number; top: string };
export type SenderSession = { name: string; host: string; session: string };
export type TitleTable = "memberships" | "experiment_memberships";
const waitingNames: Record<string, true> = {
  task: true,
  wait: true,
  sleep: true,
  "wait loop": true,
  watch: true,
  "tail (waiting)": true,
};
export const emptyUsage = { sessions: 0, median: null, max: 0, top: [] };

/** Splits the full grouped population before applying the ranking limit to either list. */
export function partitionCommands(rows: readonly (Command & { kind: string })[]) {
  const commands: Command[] = [];
  const waitingCommands: Command[] = [];
  const commandGroups: NonNullable<WorkSummary["commandGroups"]> = {
    commands: { count: 0, timed: 0, durationMs: null },
    waiting: { count: 0, timed: 0, durationMs: null },
    otherShellDurationMs: null,
  };
  for (const { kind, name, count, timed, durationMs } of rows) {
    if (kind !== "command" || count === 0) continue;
    const waiting = Object.hasOwn(waitingNames, name);
    const total = waiting ? commandGroups.waiting : commandGroups.commands;
    const ranked = waiting ? waitingCommands : commands;
    total.count += count;
    total.timed += timed;
    if (durationMs !== null) total.durationMs = (total.durationMs ?? 0) + durationMs;
    if (name === "Other shell text") commandGroups.otherShellDurationMs = durationMs;
    if (ranked.length < 12) ranked.push({ name, count, timed, durationMs });
  }
  return { commands, waitingCommands, commandGroups };
}

const sessionDistribution = `SELECT count(*) AS sessions, coalesce(max(count), 0) AS max,
  coalesce(sum(count), 0) AS total,
  avg(count) FILTER (WHERE position BETWEEN (n + 1) / 2 AND (n + 2) / 2) AS median
  FROM (SELECT count, row_number() OVER (ORDER BY count) AS position, count(*) OVER () AS n
    FROM session_counts)`;

/** Counts launches by exact parent session and recorded role, with the evidence name as a fallback. */
export function readLaunchUsage(
  db: Database,
  prefix: string,
  bindings: Bindings,
  facts: string,
  days?: { sessions: string; roles: string }
): { total: number; usage: LaunchUsage } {
  const sessions = days
    ? `(SELECT host, session_id, count FROM launches UNION ALL ${days.sessions})`
    : "launches";
  const roles = days ? `(SELECT name, count FROM launches UNION ALL ${days.roles})` : "launches";
  const result = db
    .query<UsageRow, Bindings>(`${prefix}, launch_facts AS (
    SELECT e.host, e.session_id, e.child_session, e.name ${facts}
  ), launches AS MATERIALIZED (
    SELECT f.host, f.session_id, coalesce(r.role, f.name) AS name, count(*) AS count
    FROM launch_facts f LEFT JOIN agent_work_launch_roles r
      ON r.host = f.host AND r.session_id = f.session_id AND r.child_session = f.child_session
      AND EXISTS (SELECT 1 FROM agent_work_generation a JOIN generation g ON g.id = a.id
        WHERE a.launch_roles_id = g.id)
    GROUP BY f.host, f.session_id, 3
  ), session_counts AS (
    SELECT sum(count) AS count FROM ${sessions} GROUP BY host, session_id
  ), leaders AS (
    SELECT name, sum(count) AS count FROM ${roles} GROUP BY name ORDER BY count DESC, name LIMIT 5
  ) SELECT stats.*, (SELECT json_group_array(json_object('name', name, 'count', count)) FROM leaders) AS top
  FROM (${sessionDistribution}) stats`)
    .get(bindings);
  if (!result) return { total: 0, usage: emptyUsage };
  const { total, top, ...stats } = result;
  return { total, usage: { ...stats, top: JSON.parse(top) as LaunchUsage["top"] } };
}

/** Counts compactions by their host-qualified session. */
export function readCompactionUsage(
  db: Database,
  prefix: string,
  bindings: Bindings,
  facts: string,
  days?: string
): CompactionUsage {
  const counts = `SELECT e.host, e.session_id, sum(e.count) AS count ${facts} GROUP BY e.host, e.session_id`;
  const sessions = days
    ? `SELECT host, session_id, sum(count) AS count FROM (${counts} UNION ALL ${days})
      GROUP BY host, session_id`
    : counts;
  const result = db
    .query<UsageRow, Bindings>(`${prefix}, session_counts AS MATERIALIZED (
    ${sessions}
  ), leaders AS (
    SELECT * FROM session_counts ORDER BY count DESC, host, session_id LIMIT 5
  ) SELECT stats.sessions, stats.median, stats.max, stats.total,
    (SELECT json_group_array(json_object('host', host, 'session', session_id, 'title', NULL, 'count', count))
      FROM leaders) AS top
    FROM (${sessionDistribution}) stats`)
    .get(bindings);
  if (!result) return emptyUsage;
  return {
    sessions: result.sessions,
    median: result.median,
    max: result.max,
    top: JSON.parse(result.top) as CompactionUsage["top"],
  };
}

/** Matches deliveries with a recorded session sender, including relays that name their actor. */
export function sessionSenderSql(channel: string, name: string, peerSession: string) {
  return `(${channel} IN ('envoy-agent', 'codex-agent')
    OR (${channel} = 'dispatch-relay' AND ${name} = ${peerSession}))`;
}

/** Identifies displayed senders whose counted deliveries all name the same session. */
export function readSenderSessions(
  db: Database,
  prefix: string,
  bindings: Bindings,
  facts: string,
  { senders, peak }: Pick<WorkSummary, "senders" | "peak">
): SenderSession[] {
  const names = senders.map(({ name }) => name);
  if (peak !== null && !names.includes(peak.sender)) names.push(peak.sender);
  if (names.length === 0) return [];
  return db
    .query<SenderSession, Bindings>(`${prefix}
    SELECT e.name, min(e.peer_host) AS host, min(e.peer_session) AS session ${facts}
      AND e.name IN (SELECT value FROM json_each($senderNames)) AND e.name <> 'Unknown sender'
    GROUP BY e.name
    HAVING min(${sessionSenderSql("e.channel", "e.name", "e.peer_session")}
        AND e.peer_host IS NOT NULL AND e.peer_session IS NOT NULL) = 1
      AND min(e.peer_host) = max(e.peer_host) AND min(e.peer_session) = max(e.peer_session)
  `)
    .all({ ...bindings, senderNames: JSON.stringify(names) });
}

/** Reads titles for a set of exact host and session keys. */
export function sessionTitleSql(keys: string, table: TitleTable, senderKeys?: string) {
  const otherTable = table === "memberships" ? "experiment_memberships" : "memberships";
  const extra = senderKeys
    ? `UNION ALL SELECT host, session_id, title, 0 AS primary_source FROM ${otherTable}
      WHERE (host, session_id) IN (SELECT host, session_id FROM ${senderKeys})`
    : "";
  return `SELECT host, session_id, max(title) FILTER (WHERE primary_source) AS title,
    CASE WHEN count(DISTINCT nullif(title, '')) = 1 THEN max(nullif(title, '')) END AS uniqueTitle
    FROM (SELECT host, session_id, title, 1 AS primary_source FROM ${table}
      WHERE (host, session_id) IN (SELECT host, session_id FROM ${keys}) ${extra})
    GROUP BY host, session_id`;
}
