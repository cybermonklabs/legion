import type { Database } from "bun:sqlite";
import { activityResolutionMs } from "../../../shared/timeline";
import { readIndexedActivity } from "../../model/activity-index";
import { preparedTargets } from "./target-work";

const hour = 3_600_000;
const preparedHours = [24, 168];
const maxBuckets = 168;

export function timelineBucketMs(from: number, to: number): number {
  return Math.ceil((to - from) / (maxBuckets * activityResolutionMs)) * activityResolutionMs;
}

export const preparedDensityMigrationSql = `
  CREATE TABLE timeline_density_windows (
    from_at INTEGER PRIMARY KEY, to_at INTEGER NOT NULL,
    bucket_ms INTEGER NOT NULL, generation_id TEXT NOT NULL
  ) STRICT;
  CREATE TABLE timeline_issue_density (
    from_at INTEGER NOT NULL, issue_key TEXT NOT NULL, bucket INTEGER NOT NULL, count INTEGER NOT NULL,
    PRIMARY KEY (from_at, issue_key, bucket)
  ) WITHOUT ROWID, STRICT;
`;

type DensityRow = { rowKey: string; bucket: number; count: number };

// Reads the issue periods that `writeTargetPart` wrote. It stores a window once the prepared rows
// cover it and only if it has no counts yet, so each part of a fill stores the windows it completes.
export function publishIssueDensity(
  db: Database,
  generation: string,
  retainedFrom: number,
  to: number
): void {
  const writeWindow = db.query("INSERT INTO timeline_density_windows VALUES (?, ?, ?, ?)");
  const writeDensity = db.query("INSERT INTO timeline_issue_density VALUES (?, ?, ?, ?)");
  const stored = db.query<{ n: number }, [number]>(
    "SELECT count(*) AS n FROM timeline_density_windows WHERE from_at = ?"
  );
  for (const hours of preparedHours) {
    const from = to - hours * hour;
    if (from < retainedFrom || !preparedTargets(db, generation, from) || stored.get(from)?.n)
      continue;
    const bucket = timelineBucketMs(from, to);
    // The writer has already published packed points for this generation.
    const rows = readIndexedActivity(
      db,
      `WITH population AS (
        SELECT target AS rowKey, host, session_id, from_at, to_at FROM timeline_ties WHERE kind = 'issue'
      )`,
      { from, to, bucket }
    );
    for (const row of rows) writeDensity.run(from, row.rowKey, row.bucket, row.count);
    writeWindow.run(from, to, bucket, generation);
  }
}

/** Sparse counts. An exact window with no activity returns [], not undefined. */
export function preparedIssueDensity(
  db: Database,
  generation: string,
  from: number,
  to: number,
  bucket: number,
  keys: readonly string[]
): DensityRow[] | undefined {
  let result: DensityRow[] | undefined;
  for (const row of db
    .query<
      DensityRow | { rowKey: null; bucket: null; count: null },
      [string, number, number, number, string]
    >(
      `WITH requested AS (SELECT value FROM json_each(?5))
      SELECT d.issue_key AS rowKey, d.bucket, d.count
      FROM timeline_density_windows w JOIN generation g ON g.id = w.generation_id
      LEFT JOIN timeline_issue_density d ON d.from_at = w.from_at
        AND d.issue_key IN (SELECT value FROM requested)
      WHERE w.generation_id = ?1 AND w.from_at = ?2 AND w.to_at = ?3 AND w.bucket_ms = ?4
        AND NOT EXISTS (
          SELECT 1 FROM requested r LEFT JOIN issues i ON i.issue_key = r.value WHERE i.issue_key IS NULL
        )
      ORDER BY d.issue_key, d.bucket`
    )
    .iterate(generation, from, to, bucket, JSON.stringify(keys))) {
    result ??= [];
    if (row.rowKey !== null) result.push(row);
  }
  return result;
}
