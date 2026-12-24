import type { Database } from "bun:sqlite";
import { publishingWorkCoverage, readWork, type Work } from "../../model/work-sums";
import { issueMembershipOverlap } from "./prepared-density";

const hour = 3_600_000;
const preparedHours = [24, 168];

// `target` is "issue" for an issue's sessions or "scope" for the distinct sessions of a
// project (`row_key` is the project) or of all projects (`row_key` is empty).
export const preparedWorkMigrationSql = `
  CREATE TABLE timeline_work_windows (
    from_at INTEGER PRIMARY KEY, to_at INTEGER NOT NULL, generation_id TEXT NOT NULL
  ) STRICT;
  CREATE TABLE timeline_prepared_work (
    from_at INTEGER NOT NULL, target TEXT NOT NULL, row_key TEXT NOT NULL,
    state TEXT NOT NULL, classifier_tag TEXT NOT NULL, ms INTEGER NOT NULL,
    PRIMARY KEY (from_at, target, row_key, state, classifier_tag)
  ) WITHOUT ROWID, STRICT;
`;

export type PreparedWorkTarget =
  | { target: "issue"; keys: readonly string[] }
  | { target: "scope"; key: string };

const members = `(SELECT * FROM memberships WHERE ${issueMembershipOverlap})`;
const populations = {
  issue: `SELECT issue_key AS rowKey, host, session_id FROM ${members}`,
  scope: `SELECT '' AS rowKey, m.host, m.session_id FROM ${members} m JOIN issues i USING (issue_key)
    GROUP BY m.host, m.session_id
    UNION ALL
    SELECT i.project AS rowKey, m.host, m.session_id FROM ${members} m JOIN issues i USING (issue_key)
    GROUP BY i.project, m.host, m.session_id`,
};

export function publishPreparedWork(
  db: Database,
  generation: string,
  retainedFrom: number,
  to: number
): void {
  db.run("DELETE FROM timeline_prepared_work");
  db.run("DELETE FROM timeline_work_windows");
  const writeWindow = db.query("INSERT INTO timeline_work_windows VALUES (?, ?, ?)");
  const writeWork = db.query("INSERT INTO timeline_prepared_work VALUES (?, ?, ?, ?, ?, ?)");
  for (const hours of preparedHours) {
    const from = to - hours * hour;
    if (from < retainedFrom) continue;
    for (const [target, population] of Object.entries(populations)) {
      for (const row of readWork(
        db,
        `WITH RECURSIVE population AS (${population})`,
        { from, to },
        publishingWorkCoverage
      ))
        writeWork.run(from, target, row.rowKey, row.state, row.classifier ?? "", row.ms);
    }
    writeWindow.run(from, to, generation);
  }
}

/** Rows in the order `readWork` returns them, or undefined when this window was not prepared. A
 * scope's rows carry the empty row key, as the totals population does. */
export function preparedWork(
  db: Database,
  generation: string,
  from: number,
  to: number,
  request: PreparedWorkTarget
): Work[] | undefined {
  const window = db
    .query<{ from_at: number }, [string, number, number]>(
      "SELECT from_at FROM timeline_work_windows WHERE generation_id = ? AND from_at = ? AND to_at = ?"
    )
    .get(generation, from, to);
  if (window === null) return undefined;
  const keys = request.target === "issue" ? request.keys : [request.key];
  return db
    .query<Work, [number, string, string]>(
      `SELECT CASE WHEN target = 'scope' THEN '' ELSE row_key END AS rowKey, state,
        NULLIF(classifier_tag, '') AS classifier, ms
      FROM timeline_prepared_work
      WHERE from_at = ? AND target = ? AND row_key IN (SELECT value FROM json_each(?))
      ORDER BY classifier_tag = '', row_key, state, classifier_tag`
    )
    .all(from, request.target, JSON.stringify(keys));
}
