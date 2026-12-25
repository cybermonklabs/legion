import type { Database } from "bun:sqlite";
import type { Migration } from "../../model";
import type { Bindings } from "../../selection";
import type { WorkSummary } from "./contract";
import { agentWorkReadySql } from "./window";

export const launchKindsMigration: Migration = {
  id: "agent-work.012",
  sql: `CREATE TABLE agent_work_launch_kinds (
    host TEXT NOT NULL, session_id TEXT NOT NULL, child_session TEXT NOT NULL, kind TEXT NOT NULL,
    PRIMARY KEY (host, session_id, child_session)
  ) WITHOUT ROWID, STRICT;
  DELETE FROM agent_work_fill_state;
  DELETE FROM agent_work_generation;`,
};

export const launchKindInsert = `INSERT INTO agent_work_launch_kinds
  (host,session_id,child_session,kind) VALUES (?,?,?,?)`;

export function hasLaunchKinds(db: Database) {
  return (
    db.query("SELECT 1 FROM sqlite_schema WHERE name = 'agent_work_launch_kinds'").get() !== null
  );
}

export function readLaunchKindUsage(
  db: Database,
  generation: string,
  prefix: string,
  bindings: Bindings,
  gaps: readonly { from: number; to: number }[]
): WorkSummary["subagentKinds"] {
  if (
    !hasLaunchKinds(db) ||
    !db.query("SELECT 1 FROM agent_work_fill_state WHERE generation_id = ?").get(generation)
  )
    return undefined;
  const rows = db
    .query<
      {
        kind: string;
        launches: number;
        timed: number;
        durationMs: number | null;
        knownLaunches: number;
      },
      Bindings
    >(`${prefix}, counted AS (
    SELECT k.kind, count(*) AS launches, count(e.ended_at) AS timed,
      sum(max(0, min(e.ended_at, $to) - e.started_at)) AS durationMs
    FROM agent_work_launch_kinds k CROSS JOIN agent_work_launches e USING (host,session_id,child_session)
    CROSS JOIN periods p ON p.host = e.host AND p.session_id = e.session_id
      AND p.from_at <= e.started_at AND p.to_at > e.started_at
    WHERE e.started_at >= $from AND e.started_at < $to ${agentWorkReadySql("e.started_at", gaps)}
    GROUP BY k.kind
  ) SELECT *, sum(launches) OVER () AS knownLaunches FROM counted
    ORDER BY launches DESC, kind LIMIT 5`)
    .all(bindings);
  const [first] = rows;
  if (!first) return undefined;
  return {
    knownLaunches: first.knownLaunches,
    top: rows.map(({ kind, launches, timed, durationMs }) => ({
      kind,
      launches,
      timed,
      durationMs,
    })),
  };
}
