import type { Migration, RefreshStep } from "../../model";
import { preparedDensityMigrationSql, publishIssueDensity } from "./prepared-density";
import { preparedWorkMigrationSql, publishPreparedWork } from "./prepared-work";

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
  { id: "timeline.003", sql: preparedWorkMigrationSql },
];

export function refresh(): readonly RefreshStep[] {
  return [
    {
      async prepare({ from, to }) {
        return (db, generation) => {
          db.run("DELETE FROM issue_ranks");
          db.run(`INSERT INTO issue_ranks
            WITH events AS (
              SELECT host, session_id, sum(count) AS total FROM activity GROUP BY host, session_id
            ), scored AS (
              SELECT issue_key, -sum(coalesce(total, 0)) AS activity_rank, -count(*) AS session_rank
              FROM memberships LEFT JOIN events USING (host, session_id) GROUP BY issue_key
            )
            SELECT issue_key, coalesce(activity_rank, 0), coalesce(session_rank, 0)
            FROM issues LEFT JOIN scored USING (issue_key)`);
          publishIssueDensity(db, generation, from, to);
          publishPreparedWork(db, generation, from, to);
          return undefined;
        };
      },
    },
  ];
}
