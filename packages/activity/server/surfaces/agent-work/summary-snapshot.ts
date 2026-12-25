import type { Database } from "bun:sqlite";
import type { Migration } from "../../model";
import type { Bindings, SelectionRead } from "../../selection";
import { type EventSummary, type Focus, publishedAgentWorkWindow } from "./read";
import { type CellScope, hasCurrentSummaryCells, readSummaryCells } from "./summary-cell-read";
import { writeSummaryCells } from "./summary-cells";
import { beginSummaryDayWrite, finishSummaryDayWrite } from "./summary-days";
import { type AgentWorkWindow, ceilQuarterHour, floorQuarterHour } from "./window";

export { summaryCellsMigration, summaryIssueProjectsMigration } from "./summary-cells";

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

function publishCells(
  db: Database,
  generation: string,
  from: number,
  to: number,
  force: boolean,
  previousGeneration?: string | null
) {
  const complete = publishedAgentWorkWindow(db, generation);
  if (!complete) return;
  writeSummaryCells(
    db,
    generation,
    {
      from: Math.max(ceilQuarterHour(from), complete.from),
      to: Math.min(floorQuarterHour(to), complete.to),
    },
    force,
    previousGeneration
  );
}

/** Publishes exact summary cells for the source transaction's changed scopes and quarters. */
export function publishSummaries(
  db: Database,
  generation: string,
  from: number,
  to: number,
  previousGeneration?: string | null
) {
  publishCells(db, generation, from, to, false, previousGeneration);
}

/** Reconstructs all summary cells from the existing per-session facts. */
export function rebuildSummaryCells(db: Database, generation: string, from: number, to: number) {
  publishCells(db, generation, from, to, true);
}

/** Rebuilds day rows from a committed generation's existing facts and periods. */
export function rebuildSummaryDays(db: Database, generation: string): boolean {
  return db
    .transaction(() => {
      const complete = publishedAgentWorkWindow(db, generation);
      if (!complete || !hasCurrentSummaryCells(db, generation)) return false;
      const current = db
        .query(`SELECT 1 FROM generation g
      JOIN agent_work_summary_cell_state s ON s.generation_id = g.id WHERE g.id = ?`)
        .get(generation);
      if (!current) return false;
      const days = beginSummaryDayWrite(db, generation, null, complete);
      if (!days) return false;
      finishSummaryDayWrite(db, generation, days);
      return true;
    })
    .immediate();
}

/** Reads cells when one additive scope matches the snapped selection. */
export function readPreparedSummary(
  db: Database,
  read: SelectionRead,
  focus: Focus,
  gaps: readonly AgentWorkWindow[] = []
): EventSummary | undefined {
  const { scope, generation } = read.receipt;
  if (focus.session !== null || scope.kind === "experiments" || read.from >= read.to) return;
  if (!hasCurrentSummaryCells(db, generation)) return;
  let target: CellScope;
  if (focus.issue !== null) target = ["issue", focus.issue];
  else if (scope.kind === "all") target = ["all", ""];
  else if (scope.kind === "project") target = ["project", scope.project];
  else {
    const issues = db
      .query<{ issue_key: string }, Bindings>(
        `WITH ${read.scoped} SELECT issue_key FROM scoped LIMIT 2`
      )
      .all(read.bindings);
    const issue = issues[0];
    if (issues.length !== 1 || !issue) return;
    target = ["issue", issue.issue_key];
  }
  return readSummaryCells(db, generation, target, read, gaps);
}
