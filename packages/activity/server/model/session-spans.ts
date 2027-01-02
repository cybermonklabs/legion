import type { Database } from "bun:sqlite";
import type { ClaimPeriod } from "../sources/types";
import { labelTiesCurrentSql } from "./experiments";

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
// the new generation start. A changed session whose span the refresh did not read keeps its
// span too: the span read takes the rows the store shows at the cut, so a session whose newest
// batch is still loading returns none, and rebuilding its span from its activity alone would
// narrow it. A session the store shows again returns its row, so its span is replaced as usual.
export function publishSessionSpans(db: Database, full: boolean, from: number, to: number) {
  const changed = `SELECT host, session_id FROM changed_sessions UNION SELECT host, session_id FROM stage_changed_work`;
  if (full) {
    db.run("DELETE FROM session_spans");
  } else {
    db.run(`DELETE FROM session_spans WHERE (host, session_id) IN (${changed})
      AND (host, session_id) IN (SELECT host, session_id FROM stage_session_spans)`);
    db.run("DELETE FROM session_spans WHERE to_at <= ?", [from]);
    db.run("UPDATE session_spans SET from_at = ?1 WHERE from_at < ?1", [from]);
  }
  const activityBounds = full
    ? "SELECT host, session_id, min(at), max(at) + 1 FROM activity GROUP BY host, session_id"
    : `SELECT c.host, c.session_id,
        (SELECT min(a.at) FROM activity a WHERE a.host = c.host AND a.session_id = c.session_id),
        (SELECT max(a.at) + 1 FROM activity a WHERE a.host = c.host AND a.session_id = c.session_id)
      FROM (${changed}) c
      WHERE EXISTS (SELECT 1 FROM activity a WHERE a.host = c.host AND a.session_id = c.session_id)`;
  db.run(
    `INSERT INTO session_spans
    SELECT host, session_id, max(min(from_at), ?1), min(max(to_at), ?2) FROM (
      SELECT host, session_id, from_at, to_at FROM stage_session_spans
      UNION ALL
      ${activityBounds}
    ) GROUP BY host, session_id
    HAVING min(max(to_at), ?2) > max(min(from_at), ?1)
    ON CONFLICT (host, session_id) DO UPDATE SET
      from_at = min(from_at, excluded.from_at), to_at = max(to_at, excluded.to_at)`,
    [from, to]
  );
}

/** Thrown by a read of session spans or periods when `session_spans` describe another generation
 * than the one read: a rolled-back writer published without them. `withSelection` answers it as
 * 503 `model_unavailable` until the next refresh. */
export class StaleSessionSpansError extends Error {
  constructor(readonly generation: string) {
    super(`The session spans do not describe generation ${generation}.`);
    this.name = "StaleSessionSpansError";
  }
}

/**
 * The table of each session's observed span (`host, session_id, from_at, to_at`), to join in SQL
 * that reads `generation`. Throws `StaleSessionSpansError` when the spans describe another
 * generation, so no read can count from them by mistake.
 */
export function sessionSpans(db: Database, generation: string): string {
  const stamp = db
    .query<{ id: string | null }, []>("SELECT session_spans_generation_id AS id FROM generation")
    .get()?.id;
  if (stamp !== generation) throw new StaleSessionSpansError(generation);
  return "session_spans";
}

/** A root claim row's claim periods, merged so that no two overlap. `to_at` null: not released. */
export const membershipClaimColumns = `issue_key TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
    from_at INTEGER NOT NULL, to_at INTEGER, PRIMARY KEY (issue_key, host, session_id, from_at)`;

/** Sorts `periods` and merges those that overlap or start together, so each row keys one period. */
export function mergeClaimPeriods(periods: readonly ClaimPeriod[]): ClaimPeriod[] {
  const merged: ClaimPeriod[] = [];
  for (const period of [...periods].sort((a, b) => a.from - b.from)) {
    const last = merged.at(-1);
    if (last !== undefined && (last.to === null || period.from <= last.to)) {
      if (last.to !== null && (period.to === null || period.to > last.to)) last.to = period.to;
    } else {
      merged.push({ ...period });
    }
  }
  return merged;
}

// A claim is the link's only evidence when no word of its own says the session belongs for its
// whole span. `other`, a kind this version does not name, is such a word, so a row that holds it
// keeps the whole span.
const claimOnly = `m.evidence = '["claim"]'`;

// A project label's row holds the label's issue ties of the session, and the API design gives a
// tie its own periods ("The view decides membership before projecting the intersected claim
// periods to millisecond ticks"), so a label's session belongs only inside its ties
// (`experiment_label_ties`); a launch's or a trial folder's evidence covers the whole session.
const labelTie = `m.evidence = '["issue_label"]'`;

/**
 * The periods in which each `memberships` row of `members` belongs to its issue: the session's
 * span, or, when a claim is the only evidence, the part of it inside each of the row's claim
 * periods (`membership_claims`); a claim-only row without stored periods belongs from its own
 * start to its end.
 */
function issuePeriods(members: string, spans: string) {
  return `SELECT m.*, s.from_at AS from_at, s.to_at AS to_at
    FROM (${members}) m CROSS JOIN ${spans} s ON s.host = m.host AND s.session_id = m.session_id
    WHERE NOT ${claimOnly}
    UNION ALL
    SELECT * FROM (
      SELECT m.*, max(s.from_at, coalesce(c.from_at, m.started_at)) AS from_at,
        min(s.to_at, coalesce(CASE WHEN c.issue_key IS NULL THEN m.ended_at ELSE c.to_at END, s.to_at)) AS to_at
      FROM (${members}) m CROSS JOIN ${spans} s ON s.host = m.host AND s.session_id = m.session_id
      LEFT JOIN membership_claims c
        ON c.issue_key = m.issue_key AND c.host = m.host AND c.session_id = m.session_id
        AND EXISTS (SELECT 1 FROM generation g WHERE g.membership_claims_generation_id IS g.id)
      WHERE ${claimOnly}
    ) WHERE to_at > from_at`;
}

/**
 * The label rows' tie periods of `members`, the ties clipped to the session's span in `spans` and
 * merged where they overlap or touch, cut into pieces at each period of the session's ties to an
 * issue not proved to be in the label's project (`shared`). TELEM's lost-time rules (C6 v3) credit
 * time to a project only where every issue that holds the session is proved to be in it, so a
 * `shared` piece is the label's no more. Pieces of one row are disjoint; two kept ones never touch.
 */
function labelTiePieces(members: string, spans: string) {
  return `WITH islands AS MATERIALIZED (
      SELECT experiment_id, host, session_id, min(lo) AS from_at, max(hi) AS to_at FROM (
        SELECT *, sum(reach IS NULL OR reach < lo) OVER (
          PARTITION BY experiment_id, host, session_id ORDER BY lo, hi ROWS UNBOUNDED PRECEDING
        ) AS island FROM (
          SELECT *, max(hi) OVER (
            PARTITION BY experiment_id, host, session_id ORDER BY lo, hi
            ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING
          ) AS reach FROM (
            SELECT t.experiment_id, t.host, t.session_id, max(s.from_at, t.started_at) AS lo,
              min(s.to_at, coalesce(t.ended_at, s.to_at)) AS hi
            FROM experiment_label_ties t
            CROSS JOIN ${spans} s ON s.host = t.host AND s.session_id = t.session_id
            WHERE (t.experiment_id, t.host, t.session_id) IN (
              SELECT experiment_id, host, session_id FROM (${members}) m WHERE ${labelTie}
            ) AND ${labelTiesCurrentSql}
          ) WHERE hi > lo
        )
      ) GROUP BY experiment_id, host, session_id, island
    ), rivals AS MATERIALIZED (
      SELECT i.experiment_id, i.host, i.session_id,
        max(i.from_at, r.from_at) AS from_at, min(i.to_at, r.to_at) AS to_at
      FROM islands i JOIN (${issuePeriods(
        "SELECT * FROM memberships WHERE (host, session_id) IN (SELECT host, session_id FROM islands)",
        spans
      )}) r ON (r.host, r.session_id) = (i.host, i.session_id)
        AND r.from_at < i.to_at AND r.to_at > i.from_at
      WHERE r.issue_key NOT IN (
        SELECT issue_key FROM issues
        WHERE project = substr(i.experiment_id, 1, instr(i.experiment_id, '/') - 1)
      )
    ), bounds AS (
      SELECT experiment_id, host, session_id, from_at AS at FROM islands
      UNION SELECT experiment_id, host, session_id, to_at FROM islands
      UNION SELECT experiment_id, host, session_id, from_at FROM rivals
      UNION SELECT experiment_id, host, session_id, to_at FROM rivals
    ), cuts AS (
      SELECT experiment_id, host, session_id, at AS from_at,
        lead(at) OVER (PARTITION BY experiment_id, host, session_id ORDER BY at) AS to_at
      FROM bounds
    )
    SELECT c.experiment_id, c.host, c.session_id, c.from_at, c.to_at, EXISTS (
        SELECT 1 FROM rivals r
        WHERE (r.experiment_id, r.host, r.session_id) = (c.experiment_id, c.host, c.session_id)
          AND r.from_at < c.to_at AND r.to_at > c.from_at
      ) AS shared
    FROM cuts c WHERE c.to_at > c.from_at AND EXISTS (
      SELECT 1 FROM islands i
      WHERE (i.experiment_id, i.host, i.session_id) = (c.experiment_id, c.host, c.session_id)
        AND i.from_at <= c.from_at AND i.to_at >= c.to_at
    )`;
}

/** The label rows of `members` with each period that `labelTiePieces` keeps for the label. */
function labelTiePeriods(members: string, spans: string) {
  return `SELECT m.*, p.from_at AS from_at, p.to_at AS to_at
    FROM (${members}) m JOIN (${labelTiePieces(members, spans)}) p
      ON (p.experiment_id, p.host, p.session_id) = (m.experiment_id, m.host, m.session_id)
    WHERE ${labelTie} AND NOT p.shared`;
}

/**
 * The pieces of the label rows' tie periods in `experiment_memberships` rows `members` that
 * `belongingPeriods` leaves out because the session is then also tied to an issue not proved to
 * be in the label's project (`experiment_id, host, session_id, from_at, to_at`). The SQL reads
 * `generation`; it throws `StaleSessionSpansError` when the spans describe another.
 */
export function labelSharedPeriods(db: Database, generation: string, members: string): string {
  return `SELECT experiment_id, host, session_id, from_at, to_at
    FROM (${labelTiePieces(members, sessionSpans(db, generation))}) WHERE shared`;
}

/**
 * The periods in which each membership row's session belongs to its issue or experiment: the
 * session's observed span, or, when a claim is the only evidence, the part of that span inside
 * each of the row's claim periods (`membership_claims`). A claim-only row without stored periods
 * belongs from its own start to its end. A project label's row belongs inside its label ties,
 * except where an issue not proved to be in the label's project also holds the session, or, when
 * the generation's writer kept no ties, from its own start to its end. `members` selects rows
 * of `memberships` (`issue`) or `experiment_memberships` (`experiment`, which has no claim rows);
 * the result keeps their columns and adds `from_at` and `to_at`, one row per period. Sessions
 * without a span have no row. The SQL reads `generation`; it throws `StaleSessionSpansError` when
 * the spans describe another.
 */
export function belongingPeriods(
  db: Database,
  generation: string,
  members: string,
  kind: "issue" | "experiment"
): string {
  const spans = sessionSpans(db, generation);
  if (kind === "issue") return issuePeriods(members, spans);
  return `SELECT m.*, s.from_at AS from_at, s.to_at AS to_at
    FROM (${members}) m CROSS JOIN ${spans} s ON s.host = m.host AND s.session_id = m.session_id
    WHERE NOT ${labelTie}
    UNION ALL
    ${labelTiePeriods(members, spans)}
    UNION ALL
    SELECT * FROM (
      SELECT m.*, max(s.from_at, m.started_at) AS from_at,
        min(s.to_at, coalesce(m.ended_at, s.to_at)) AS to_at
      FROM (${members}) m CROSS JOIN ${spans} s ON s.host = m.host AND s.session_id = m.session_id
      WHERE ${labelTie} AND NOT ${labelTiesCurrentSql}
    ) WHERE to_at > from_at`;
}
