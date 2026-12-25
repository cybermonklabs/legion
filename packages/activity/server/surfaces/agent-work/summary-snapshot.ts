import type { Database } from "bun:sqlite";
import type { Migration } from "../../model";
import type { SelectionRead } from "../../selection";
import {
  type EventSummary,
  type Focus,
  publishedAgentWorkWindow,
  summarizePublishedEvents,
} from "./read";
import { ceilQuarterHour, floorQuarterHour } from "./window";

export const summaryMigration: Migration = {
  id: "agent-work.002",
  sql: `
    CREATE TABLE agent_work_summaries (
      generation_id TEXT NOT NULL, project TEXT NOT NULL, from_at INTEGER NOT NULL, to_at INTEGER NOT NULL,
      summary TEXT NOT NULL,
      PRIMARY KEY (generation_id, project, from_at, to_at)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX agent_work_events_kind_name_at ON agent_work_events
      (kind, name, at DESC, host DESC, session_id DESC, id DESC);
  `,
};

/** Writes the day and week summaries for the complete quarters in the new generation. */
export function publishSummaries(db: Database, generation: string, from: number, to: number) {
  db.run("DELETE FROM agent_work_summaries");
  const complete = publishedAgentWorkWindow(db, generation);
  if (!complete) return;
  const start = Math.max(ceilQuarterHour(from), complete.from);
  const end = Math.min(floorQuarterHour(to), complete.to);
  if (start >= end) return;
  const projects = db
    .query<{ project: string }, []>(`
    SELECT DISTINCT i.project FROM memberships m JOIN issues i USING (issue_key) UNION SELECT ''
  `)
    .all();
  const starts = new Set([24, 168].map((hours) => Math.max(start, end - hours * 3_600_000)));
  const insert = db.query("INSERT INTO agent_work_summaries VALUES (?, ?, ?, ?, ?)");
  for (const { project } of projects) {
    for (const from of starts) {
      const summary = summarizePublishedEvents(db, { from, to: end }, project);
      insert.run(generation, project, from, end, JSON.stringify(summary));
    }
  }
}

/** Reads a prepared summary only for its exact generation, selection and bounds. */
export function readPreparedSummary(
  db: Database,
  read: SelectionRead,
  focus: Focus
): EventSummary | undefined {
  if (focus.issue !== null || focus.session !== null) return;
  const { scope, generation } = read.receipt;
  if (scope.kind !== "all" && scope.kind !== "project") return;
  if (read.from >= read.to) return;
  const row = db
    .query<{ summary: string }, [string, string, number, number]>(`SELECT summary
    FROM agent_work_summaries WHERE generation_id = ? AND project = ? AND from_at = ? AND to_at = ?
      AND json_type(summary, '$.partialClaims') = 'array'`)
    .get(generation, scope.kind === "all" ? "" : scope.project, read.from, read.to);
  return row ? (JSON.parse(row.summary) as EventSummary) : undefined;
}
