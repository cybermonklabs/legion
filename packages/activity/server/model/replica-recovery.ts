import type { Database } from "bun:sqlite";
import { replicaStatusUnavailable } from "../../shared/contract";

export const coreReplicaRead = "";
export const uncheckedSurfaceHistory =
  "Saved history lacks replica verification. Results may be incomplete.";

export function historyReplicaSources(db: Database, surface: string): string[] {
  return db
    .query<{ source: string }, [string]>(
      "SELECT source FROM replica_coverage_notices WHERE surface = ?"
    )
    .all(surface)
    .map(({ source }) => source);
}

const retainedSessions = `
  SELECT host, session_id FROM stage_held_sessions
  UNION SELECT host, session_id FROM stage_cut_held WHERE data_at IS NOT NULL
  UNION SELECT host, session_id FROM stage_session_work_history WHERE disposition <> 'recovered'
  UNION SELECT r.host, r.session_id FROM stage_interval_revisions r
    WHERE NOT EXISTS (
      SELECT 1 FROM stage_revision_answers a WHERE (a.host, a.session_id) = (r.host, r.session_id)
    )`;

export function pendingReplicaSources(db: Database, surface: string): string[] {
  return db
    .query<{ source: string }, [string]>(
      "SELECT source FROM replica_pending_reads WHERE surface = ?"
    )
    .all(surface)
    .map(({ source }) => source);
}

export function replicaSourcesToRetry(db: Database, surface: string): string[] {
  return db
    .query<{ source: string }, [string]>(
      `SELECT source FROM replica_pending_reads WHERE surface = ?1
       UNION SELECT source FROM replica_coverage_notices WHERE surface = ?1`
    )
    .all(surface)
    .map(({ source }) => source);
}

export function adoptLegacyReplicaRecovery(db: Database) {
  db.run(
    `WITH notices AS (
       SELECT source FROM coverage WHERE state = 'unknown' AND detail = ?
       UNION SELECT source FROM replica_coverage_notices WHERE surface = ''
     ), owners AS (
       SELECT '' AS surface
       UNION SELECT surface FROM surface_preparations WHERE generation_id IS NOT NULL
     )
     INSERT OR IGNORE INTO replica_pending_reads (surface, source)
     SELECT surface, source FROM owners CROSS JOIN notices`,
    [replicaStatusUnavailable]
  );
  db.run("DELETE FROM replica_coverage_notices WHERE surface = ''");
  db.run("DELETE FROM surface_replica_reads");
}

export function publishReplicaRead(
  db: Database,
  surface: string,
  unavailable: ReadonlySet<string>,
  replaced: boolean
) {
  if (replaced) {
    const clear = db.query("DELETE FROM replica_pending_reads WHERE surface = ? AND source = ?");
    for (const source of pendingReplicaSources(db, surface))
      if (!unavailable.has(source)) clear.run(surface, source);
  }
  const remember = db.query("INSERT OR IGNORE INTO replica_pending_reads VALUES (?, ?)");
  for (const source of unavailable) remember.run(surface, source);
}

export function publishCoreReplicaRead(
  db: Database,
  unavailable: ReadonlySet<string>,
  full: boolean
) {
  db.query(`WITH retained AS MATERIALIZED (${retainedSessions})
    DELETE FROM replica_retained_sessions AS s WHERE NOT EXISTS (
      SELECT 1 FROM retained k WHERE k.host = s.host AND k.session_id = s.session_id
    )`).run();
  if (full) {
    const recovered = pendingReplicaSources(db, coreReplicaRead).filter(
      (source) => !unavailable.has(source)
    );
    if (recovered.length > 0)
      db.query(`INSERT OR IGNORE INTO replica_retained_sessions (source, host, session_id)
        SELECT s.value, r.host, r.session_id FROM json_each(?) s CROSS JOIN (${retainedSessions}) r
      `).run(JSON.stringify(recovered));
  }
  publishReplicaRead(db, coreReplicaRead, unavailable, full);
}
