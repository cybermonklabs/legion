import type { Database } from "bun:sqlite";
import { iso } from "../../selection";
import type { EventSummary } from "./read";
import { quarterHourMs } from "./window";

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
  scope: CellScope,
  { from, to }: CellWindow
): EventSummary {
  const filter = "scope_kind = ?1 AND scope_id = ?2 AND bucket_at >= ?3 AND bucket_at < ?4";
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
  return {
    totals,
    commands: rows
      .filter(({ kind, count }) => kind === "command" && count > 0)
      .map(({ name, count, timed, durationMs }) => ({ name, count, timed, durationMs }))
      .slice(0, 12),
    models: rows
      .filter(({ kind, count }) => kind === "model" && count > 0)
      .map(({ name, count, outputTokens }) => ({ name, count, outputTokens }))
      .slice(0, 12),
    senders: rows
      .filter(({ kind, count }) => kind === "message" && count > 0)
      .map(({ name, count }) => ({ name, count }))
      .slice(0, 12),
    messageBuckets: Array.from({ length: Math.ceil((to - from) / step) }, (_, i) => ({
      from: iso(from + i * step),
      to: iso(Math.min(to, from + (i + 1) * step)),
      count: counts.get(i) ?? 0,
    })),
    peak: peak && {
      from: iso(peak.at),
      to: iso(peak.at + quarterHourMs),
      sender: peak.sender,
      count: peak.count,
      recipients: peak.recipients,
    },
    partialClaims: [...claims].sort(),
    unresolvedPairs: rows.some(({ kind, unresolved }) => kind === "between" && unresolved !== 0),
  };
}
