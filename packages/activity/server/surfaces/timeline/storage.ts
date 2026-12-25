import type { Migration, RefreshStep } from "../../model";
import { preparedDensityMigrationSql, publishIssueDensity } from "./prepared-density";
import { publishTargetRanks, publishTargetWork } from "./target-work";

export const migrations: readonly Migration[] = [
  {
    id: "timeline.001",
    sql: `
      CREATE TABLE IF NOT EXISTS issue_ranks (
        issue_key TEXT PRIMARY KEY, activity_rank INTEGER NOT NULL, session_rank INTEGER NOT NULL
      ) STRICT;
      CREATE INDEX IF NOT EXISTS issue_rank_order ON issue_ranks (activity_rank, session_rank, issue_key);
      INSERT OR IGNORE INTO issue_ranks SELECT issue_key, 0, 0 FROM issues;
    `,
  },
  {
    id: "timeline.002",
    sql: `
      ${preparedDensityMigrationSql}
      CREATE INDEX timeline_markers_issue_at_kind ON markers (issue_key, at, kind);
      CREATE INDEX timeline_memberships_issue_session_window ON memberships
        (issue_key, host, session_id, started_at, ended_at);
    `,
  },
  {
    id: "timeline.003",
    sql: `
      CREATE TABLE timeline_work_windows (
        from_at INTEGER PRIMARY KEY, to_at INTEGER NOT NULL, generation_id TEXT NOT NULL
      ) STRICT;
      CREATE TABLE timeline_prepared_work (
        from_at INTEGER NOT NULL, target TEXT NOT NULL, row_key TEXT NOT NULL,
        state TEXT NOT NULL, classifier_tag TEXT NOT NULL, ms INTEGER NOT NULL,
        PRIMARY KEY (from_at, target, row_key, state, classifier_tag)
      ) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "timeline.004",
    sql: `
      DROP TABLE IF EXISTS timeline_prepared_work;
      DROP TABLE IF EXISTS timeline_work_windows;
      CREATE TABLE timeline_work_generation (
        singleton INTEGER PRIMARY KEY CHECK (singleton = 1), generation_id TEXT NOT NULL
      ) STRICT;
      CREATE TABLE timeline_ties (
        kind TEXT NOT NULL, target TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
        from_at INTEGER NOT NULL, to_at INTEGER NOT NULL CHECK (to_at > from_at),
        PRIMARY KEY (kind, target, host, session_id, from_at)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX timeline_ties_session ON timeline_ties (kind, host, session_id);
      CREATE TABLE timeline_target_hours (
        kind TEXT NOT NULL, target TEXT NOT NULL, hour INTEGER NOT NULL,
        state TEXT NOT NULL, classifier_tag TEXT NOT NULL, ms INTEGER NOT NULL,
        PRIMARY KEY (kind, target, hour, state, classifier_tag)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE timeline_target_members (
        kind TEXT NOT NULL, target TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
        started_at INTEGER NOT NULL, ended_at INTEGER, complete_through INTEGER,
        PRIMARY KEY (kind, target, host, session_id, started_at)
      ) WITHOUT ROWID, STRICT;
    `,
  },
  {
    // Rows that an earlier writer prepared put sessions in windows by their stored membership
    // span, so the reader must not use them before this writer publishes.
    id: "timeline.005",
    sql: `
      DROP TABLE timeline_target_members;
      DROP TABLE timeline_ties;
      DROP INDEX timeline_memberships_issue_session_window;
      CREATE TABLE timeline_ties (
        kind TEXT NOT NULL, target TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
        from_at INTEGER NOT NULL, to_at INTEGER NOT NULL CHECK (to_at > from_at), work_to INTEGER,
        PRIMARY KEY (kind, target, host, session_id, from_at)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX timeline_ties_session ON timeline_ties (kind, host, session_id);
      DELETE FROM timeline_target_hours;
      DELETE FROM timeline_work_generation;
      DELETE FROM timeline_issue_density;
      DELETE FROM timeline_density_windows;
    `,
  },
  {
    // Each issue's and experiment's active effort in the last day and the last 7 days, so a page
    // of a rolling window ranks its rows without reading every target's work.
    id: "timeline.006",
    sql: `
      CREATE TABLE timeline_target_ranks (
        from_at INTEGER NOT NULL, to_at INTEGER NOT NULL, kind TEXT NOT NULL, target TEXT NOT NULL,
        work_ms INTEGER NOT NULL,
        PRIMARY KEY (from_at, to_at, kind, target)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE timeline_rank_windows (
        from_at INTEGER NOT NULL, to_at INTEGER NOT NULL, generation_id TEXT NOT NULL,
        PRIMARY KEY (from_at, to_at)
      ) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "issue-time.005",
    sql: `
      DROP TABLE IF EXISTS issue_time_generation;
      DROP TABLE IF EXISTS issue_time_windows;
      DROP TABLE IF EXISTS issue_time_members;
      DROP TABLE IF EXISTS issue_time_sessions;
      DROP TABLE IF EXISTS issue_time_parts;
      DROP TABLE IF EXISTS issue_time_observed_days;
      DROP TABLE IF EXISTS issue_time_session_checks;
      DROP TABLE IF EXISTS issue_time_reconciled_generation;
      DROP TABLE IF EXISTS issue_time_active_generation;
      DROP TABLE IF EXISTS issue_time_active_session_checks;
      DROP TABLE IF EXISTS issue_time_active_parts;
    `,
  },
];

/** The Timeline step's surface name. A read uses the step's prepared periods, sums, rankings and
 * bucket counts only when they belong to the receipt's generation, and otherwise computes from
 * the current core tables. */
export const timelineSurface = "timeline";

/** Each issue's rank by activity, then by sessions, from the generation's core tables. */
export const issueRanksSql = `WITH events AS (
    SELECT host, session_id, sum(count) AS total FROM activity GROUP BY host, session_id
  ), scored AS (
    SELECT issue_key, -sum(coalesce(total, 0)) AS activity_rank, -count(*) AS session_rank
    FROM memberships LEFT JOIN events USING (host, session_id) GROUP BY issue_key
  )
  SELECT issue_key, coalesce(activity_rank, 0) AS activity_rank,
    coalesce(session_rank, 0) AS session_rank
  FROM issues LEFT JOIN scored USING (issue_key)`;

export function refresh(): readonly RefreshStep[] {
  return [
    {
      surface: timelineSurface,
      async prepare({ from, to }) {
        return (db, generation) => {
          db.run("DELETE FROM issue_ranks");
          db.run(`INSERT INTO issue_ranks ${issueRanksSql}`);
          publishTargetWork(db, generation);
          publishTargetRanks(db, generation, from, to);
          publishIssueDensity(db, generation, from, to);
          return undefined;
        };
      },
    },
  ];
}
