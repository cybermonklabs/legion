import type { Database } from "bun:sqlite";

// A session's observed span is the first to the last time the generation records for it: its
// transcript span, its activity points and its counted intervals, clipped to the generation.
// The end is exclusive. The span stored with an issue membership is a copy that the store does
// not update when the session continues, so no window or row membership reads it.
export const sessionSpansMigrationSql = `
  CREATE TABLE session_spans (
    host TEXT NOT NULL, session_id TEXT NOT NULL,
    from_at INTEGER NOT NULL, to_at INTEGER NOT NULL CHECK (to_at > from_at),
    PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;
  ALTER TABLE generation ADD COLUMN session_spans_generation_id TEXT;
`;

export const stageSessionSpansSql = `
  CREATE TEMP TABLE stage_session_spans (
    host TEXT NOT NULL, session_id TEXT NOT NULL, from_at INTEGER NOT NULL, to_at INTEGER NOT NULL,
    PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT
`;

/** Adds a recorded time range of one session to the staged spans. */
export function createSpanStager(db: Database) {
  const observe = db.query(`INSERT INTO stage_session_spans VALUES (?, ?, ?, ?)
    ON CONFLICT (host, session_id) DO UPDATE SET
      from_at = min(from_at, excluded.from_at), to_at = max(to_at, excluded.to_at)`);
  return (host: string, sessionId: string, from: number, to: number) => {
    observe.run(host, sessionId, from, to);
  };
}

// An incremental publish stages only changed sessions. The others keep their span, clipped to
// the new generation start.
export function publishSessionSpans(db: Database, full: boolean, from: number, to: number) {
  if (full) {
    db.run("DELETE FROM session_spans");
  } else {
    db.run(
      "DELETE FROM session_spans WHERE (host, session_id) IN (SELECT host, session_id FROM changed_sessions)"
    );
    db.run("DELETE FROM session_spans WHERE to_at <= ?", [from]);
    db.run("UPDATE session_spans SET from_at = ?1 WHERE from_at < ?1", [from]);
  }
  db.run(
    `INSERT INTO session_spans
    SELECT host, session_id, max(min(from_at), ?1), min(max(to_at), ?2) FROM (
      SELECT host, session_id, from_at, to_at FROM stage_session_spans
      UNION ALL
      SELECT host, session_id, min(at), max(at) + 1 FROM stage_activity GROUP BY host, session_id
    ) GROUP BY host, session_id
    HAVING min(max(to_at), ?2) > max(min(from_at), ?1)`,
    [from, to]
  );
}

/** Whether `session_spans` describe this generation. A rolled-back writer leaves them stale. */
export function hasSessionSpans(db: Database, generation: string): boolean {
  return (
    db
      .query<{ id: string | null }, []>("SELECT session_spans_generation_id AS id FROM generation")
      .get()?.id === generation
  );
}

const claimOnly = `m.evidence = '["claim"]'`;
const belongsFrom = `CASE WHEN ${claimOnly} THEN max(s.from_at, m.started_at) ELSE s.from_at END`;
const belongsTo = `CASE WHEN ${claimOnly} THEN min(s.to_at, coalesce(m.ended_at, s.to_at)) ELSE s.to_at END`;

/**
 * The period in which each membership row's session belongs to its issue or experiment: the
 * session's observed span, or, when a claim is the only evidence, the part of that span from the
 * claim to its release. `members` selects rows of `memberships` or `experiment_memberships`; the
 * result keeps their columns and adds `from_at` and `to_at`. Sessions without a span have no row.
 */
export function belongingPeriods(members: string): string {
  return `SELECT m.*, ${belongsFrom} AS from_at, ${belongsTo} AS to_at
    FROM (${members}) m CROSS JOIN session_spans s ON s.host = m.host AND s.session_id = m.session_id
    WHERE ${belongsTo} > ${belongsFrom}`;
}
