import type { Database } from "bun:sqlite";
import { iso } from "../../selection";
import { readPreparedSenderSessions } from "./prepared-senders";
import type { EventSummary } from "./read";
import { currentSummaryDays } from "./summary-days";
import {
  emptyUsage,
  partitionCommands,
  readCompactionUsage,
  readLaunchUsage,
} from "./summary-details";
import { containsGroup } from "./summary-group-sql";
import { type AgentWorkWindow, agentWorkReadySql, quarterHourMs } from "./window";

export type CellScope = ["issue" | "project" | "all", string];

/** Checks that cells and per-session facts were published together. */
export function hasCurrentSummaryCells(db: Database, generation: string): boolean {
  return (
    db.query("SELECT 1 FROM sqlite_schema WHERE name = 'agent_work_summary_cells'").get() !==
      null &&
    db
      .query("SELECT 1 FROM agent_work_generation WHERE id = ?1 AND cells_id = ?1")
      .get(generation) !== null
  );
}

type Kind = "command" | "model" | "subagent" | "compaction" | "message" | "between";
type CellWindow = { from: number; to: number };
const totalsField = {
  command: "commands",
  model: "modelRecords",
  subagent: "subagents",
  compaction: "compactions",
  message: "messages",
  between: "betweenIssues",
} as const;
const partialLabel = {
  command: "commands",
  model: "model records",
  compaction: "compactions",
  message: "messages received",
  between: "messages between issues",
  subagent: "subagents",
} as const;

/** Reads one additive scope without changing either of the requested quarter bounds. */
export function readSummaryCells(
  db: Database,
  generation: string,
  scope: CellScope,
  { from, to }: CellWindow,
  gaps: readonly AgentWorkWindow[] = []
): EventSummary {
  const filter = `scope_kind = ?1 AND scope_id = ?2 AND bucket_at >= ?3 AND bucket_at < ?4
    ${agentWorkReadySql("bucket_at", gaps)}`;
  const bindings = [...scope, from, to] as const;
  const rows = db
    .query<
      {
        kind: Kind;
        name: string;
        count: number;
        timed: number;
        durationMs: number | null;
        outputTokens: number | null;
        partial: number;
        unresolved: number;
      },
      [string, string, number, number]
    >(`SELECT kind, name, sum(count) AS count, sum(timed) AS timed,
    sum(duration_ms) AS durationMs, sum(output_tokens) AS outputTokens, max(partial) AS partial,
    max(unresolved) AS unresolved
    FROM agent_work_summary_cells WHERE ${filter}
    GROUP BY kind, name ORDER BY durationMs DESC, count DESC, name`)
    .all(...bindings);
  const totals = {
    commands: 0,
    modelRecords: 0,
    subagents: 0,
    compactions: 0,
    messages: 0,
    betweenIssues: 0,
  };
  const claims = new Set<string>();
  for (const row of rows) {
    totals[totalsField[row.kind]] += row.count;
    if (row.partial) claims.add(partialLabel[row.kind]);
  }
  const step = Math.max(
    quarterHourMs,
    Math.ceil((to - from) / (168 * quarterHourMs)) * quarterHourMs
  );
  const histogram = db
    .query<{ bucket: number; count: number }, [string, string, number, number, number]>(`
    SELECT (bucket_at - ?3) / ?5 AS bucket, sum(count) AS count FROM agent_work_summary_cells
    WHERE ${filter} AND kind = 'message' GROUP BY bucket
  `)
    .all(...bindings, step);
  const counts = new Map(histogram.map(({ bucket, count }) => [bucket, count]));
  const peak = db
    .query<
      { at: number; sender: string; count: number; recipients: number },
      [string, string, number, number]
    >(`
    SELECT bucket_at AS at, name AS sender, count, recipients FROM agent_work_summary_cells
    WHERE ${filter} AND kind = 'message' AND count > 0 AND name <> 'Unknown sender'
    ORDER BY count DESC, bucket_at, name LIMIT 1
  `)
    .get(...bindings);
  const senderRows = rows.filter(({ kind, count }) => kind === "message" && count > 0);
  const senders = senderRows.slice(0, 12).map(({ name, count }) => ({ name, count }));
  const peakSender =
    peak && !senders.some(({ name }) => name === peak.sender)
      ? senderRows.find(({ name }) => name === peak.sender)
      : undefined;
  const messagePeak = peak && {
    from: iso(peak.at),
    to: iso(peak.at + quarterHourMs),
    sender: peak.sender,
    count: peak.count,
    recipients: peak.recipients,
  };
  const days =
    gaps.length === 0 && (totals.subagents > 0 || totals.compactions > 0)
      ? currentSummaryDays(db, generation, { from, to })
      : null;
  const factBindings = {
    scopeKind: scope[0],
    scopeId: scope[1],
    from,
    to,
    ...(days && { dayFrom: days.from, dayTo: days.to }),
  };
  const daySources = days
    ? `, selection_edges(lo, hi) AS (
      SELECT $from, $dayFrom WHERE $from < $dayFrom
      UNION ALL SELECT $dayTo, $to WHERE $dayTo < $to
    ), summary_days AS MATERIALIZED (
      SELECT * FROM agent_work_summary_days WHERE scope_kind = $scopeKind AND scope_id = $scopeId
      AND day_at >= $dayFrom AND day_at < $dayTo
    )`
    : "";
  const prefix = `WITH periods AS NOT MATERIALIZED (
    SELECT host, session_id, from_at, to_at FROM agent_work_summary_periods
    WHERE scope_kind = $scopeKind AND scope_id = $scopeId
  )${daySources}`;
  const period = "CROSS JOIN periods p ON p.host = e.host AND p.session_id = e.session_id";
  const facts = (table: string, at: string, membership: string) =>
    days
      ? `FROM selection_edges w CROSS JOIN ${table} e
        ON ${at} >= w.lo AND ${at} < w.hi ${period} AND ${membership} WHERE 1`
      : `FROM ${table} e ${period} AND ${membership} WHERE ${at} >= $from AND ${at} < $to
        ${agentWorkReadySql(at, gaps)}`;
  const subagentUsage =
    totals.subagents === 0
      ? emptyUsage
      : readLaunchUsage(
          db,
          prefix,
          factBindings,
          facts(
            "agent_work_launches",
            "e.started_at",
            "p.from_at <= e.started_at AND p.to_at > e.started_at"
          ),
          days
            ? {
                sessions: "SELECT host, session_id, launches FROM summary_days WHERE launches > 0",
                roles: `SELECT r.key, r.value FROM summary_days d
                  CROSS JOIN json_each(d.launch_roles) r WHERE d.launches > 0`,
              }
            : undefined
        ).usage;
  const compactionUsage =
    totals.compactions === 0
      ? emptyUsage
      : readCompactionUsage(
          db,
          prefix,
          factBindings,
          `${facts("agent_work_activity", "e.bucket_at", containsGroup)} AND e.kind = 'compaction'`,
          days
            ? "SELECT host, session_id, compactions FROM summary_days WHERE compactions > 0"
            : undefined
        );
  const senderSessions = readPreparedSenderSessions(
    db,
    bindings,
    peakSender ? [...senders, { name: peakSender.name, count: peakSender.count }] : senders,
    gaps
  );
  return {
    totals,
    ...partitionCommands(rows),
    subagentUsage,
    compactionUsage,
    senderSessions,
    models: rows
      .filter(({ kind, count }) => kind === "model" && count > 0)
      .map(({ name, count, outputTokens }) => ({ name, count, outputTokens }))
      .slice(0, 12),
    senders,
    messageBuckets: Array.from({ length: Math.ceil((to - from) / step) }, (_, i) => ({
      from: iso(from + i * step),
      to: iso(Math.min(to, from + (i + 1) * step)),
      count: counts.get(i) ?? 0,
    })),
    peak: messagePeak,
    partialClaims: [...claims].sort(),
    unresolvedPairs: rows.some(({ kind, unresolved }) => kind === "between" && unresolved !== 0),
  };
}
