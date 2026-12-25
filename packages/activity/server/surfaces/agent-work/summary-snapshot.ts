import type { Database } from "bun:sqlite";
import type { Migration } from "../../model";
import { belongingPeriods } from "../../model/session-spans";
import type { SelectionRead } from "../../selection";
import { type EventSummary, type Focus, summarizePublishedEvents } from "./read";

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

/** Writes the event aggregates for the rolling windows resolved against this generation. */
export function publishSummaries(db: Database, generation: string, from: number, to: number) {
  db.run("DELETE FROM agent_work_summaries");
  db.run(`CREATE TEMP TABLE IF NOT EXISTS agent_work_publish_issues (
    host TEXT NOT NULL, session_id TEXT NOT NULL, from_at INTEGER NOT NULL, to_at INTEGER NOT NULL,
    issue_key TEXT NOT NULL, project TEXT NOT NULL,
    PRIMARY KEY (host, session_id, from_at, issue_key)
  ) WITHOUT ROWID, STRICT`);
  const membership = belongingPeriods(
    "SELECT m.*, i.project FROM memberships m JOIN issues i USING (issue_key)",
    "issue"
  );
  db.run(`INSERT INTO agent_work_publish_issues
    SELECT host, session_id, from_at, to_at, issue_key, project FROM (${membership})`);
  db.run(
    "CREATE INDEX IF NOT EXISTS temp.agent_work_publish_project ON agent_work_publish_issues (project, host, session_id)"
  );
  const projects = db
    .query<{ project: string }, []>(`SELECT DISTINCT project FROM temp.agent_work_publish_issues
    UNION SELECT ''`)
    .all();
  const starts = new Set([24, 168].map((hours) => Math.max(from, to - hours * 3_600_000)));
  const insert = db.query("INSERT INTO agent_work_summaries VALUES (?, ?, ?, ?, ?)");
  for (const { project } of projects) {
    for (const start of starts) {
      const summary = summarizePublishedEvents(db, { from: start, to }, project, generation);
      insert.run(generation, project, start, to, JSON.stringify(summary));
    }
  }
  db.run("DELETE FROM temp.agent_work_publish_issues");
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
  const currentSchema = db
    .query(`SELECT 1 FROM sqlite_schema WHERE name = 'agent_work_summaries'
    AND EXISTS (SELECT 1 FROM pragma_table_info('agent_work_generation') WHERE name = 'buckets_id')`)
    .get();
  if (!currentSchema) return;
  const row = db
    .query<{ summary: string }, [string, string, number, number]>(`SELECT summary
    FROM agent_work_summaries WHERE generation_id = ? AND project = ? AND from_at = ? AND to_at = ?`)
    .get(generation, scope.kind === "all" ? "" : scope.project, read.from, read.to);
  return row ? (JSON.parse(row.summary) as EventSummary) : undefined;
}
