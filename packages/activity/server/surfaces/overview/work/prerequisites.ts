import type { Database } from "bun:sqlite";
import type { Bindings } from "../../../selection";
import { snapshotAt } from "../claims";

function holdsLink(snapshot: string, blocker: string) {
  return `EXISTS (SELECT 1 FROM overview_work_edge x
    WHERE (x.issue_key, x.at, x.event_id, x.observed_at, x.blocker)
      = (${snapshot}.issue_key, ${snapshot}.at, ${snapshot}.event_id, ${snapshot}.observed_at, ${blocker}))`;
}

function linkStart(issue: string, blocker: string) {
  return `(SELECT f.rowid FROM overview_work_snapshot f
    WHERE f.issue_key = ${issue} AND f.at <= $to AND f.observed_at <= $observedAt
      AND ${holdsLink("f", blocker)}
      AND NOT EXISTS (SELECT 1 FROM overview_work_snapshot g
        WHERE g.issue_key = ${issue} AND g.at <= $to AND g.observed_at <= $observedAt
          AND (g.at, g.event_id, g.observed_at) > (f.at, f.event_id, f.observed_at)
          AND NOT ${holdsLink("g", blocker)})
    ORDER BY f.at, f.event_id, f.observed_at LIMIT 1)`;
}

const links = `JOIN overview_work_edge e ON (e.issue_key, e.at, e.event_id, e.observed_at)
    = (i.issue_key, i.at, i.event_id, i.observed_at)`;
const lookupBlocker = `LEFT JOIN overview_work_snapshot b ON b.rowid = ${snapshotAt("e.blocker")}`;

/** The first open prerequisite of a waiting issue, and how many open prerequisites it has. */
export type OpenPrerequisite = {
  issueKey: string;
  blocker: string;
  open: number;
  linkedAt: number;
  linkObservedAt: number;
};

/**
 * The first open prerequisite, by blocker key, of each named issue that is open in its own
 * snapshot at the cut. A prerequisite is a link in that snapshot whose blocker is open in the
 * blocker's own snapshot at the cut. `linkedAt` and `linkObservedAt` are the event time and the
 * receipt time of the first snapshot at or before the cut that holds the link since the issue last
 * held no such link, so a later edit of the issue does not move them.
 */
export function openPrerequisites(
  db: Database,
  keys: readonly string[],
  to: number,
  observedAt: number
): Map<string, OpenPrerequisite> {
  if (keys.length === 0) return new Map();
  const rows = db
    .query<OpenPrerequisite, [Bindings]>(`WITH waiting AS MATERIALIZED (
      SELECT i.* FROM json_each($keys) k
      JOIN overview_work_snapshot i ON i.rowid = ${snapshotAt("k.value")}
      WHERE i.state = 'open'
    ), open_edges AS (
      SELECT i.issue_key, e.blocker, count(*) OVER (PARTITION BY i.issue_key) AS open,
        row_number() OVER (PARTITION BY i.issue_key ORDER BY e.blocker) AS n
      FROM waiting i ${links} ${lookupBlocker}
      WHERE b.state = 'open'
    )
    SELECT o.issue_key AS issueKey, o.blocker, o.open, l.at AS linkedAt,
      l.observed_at AS linkObservedAt
    FROM open_edges o JOIN overview_work_snapshot l ON l.rowid = ${linkStart("o.issue_key", "o.blocker")}
    WHERE o.n = 1`)
    .all({ keys: JSON.stringify(keys), to, observedAt });
  return new Map(rows.map((row) => [row.issueKey, row]));
}
