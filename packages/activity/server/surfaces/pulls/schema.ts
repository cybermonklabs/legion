import type { Database } from "bun:sqlite";
import type { Migration } from "../../model";
import { failedOutcomes } from "./contract";
import {
  aggregates,
  countBindings,
  countsSql,
  evidence,
  evidenceFilters,
  hourMs,
  metricNames,
  metrics,
  rollingHours,
} from "./counts";

const failed = failedOutcomes.map((outcome) => `'${outcome}'`).join(", ");

export const migrations: readonly Migration[] = [
  {
    id: "pulls.001",
    sql: `
    CREATE TABLE pulls_cut (
      generation TEXT PRIMARY KEY, captured INTEGER NOT NULL, window_to INTEGER NOT NULL
    ) STRICT;
    CREATE TABLE pulls_credit (
      repo TEXT NOT NULL, number INTEGER NOT NULL, issue_key TEXT NOT NULL, project TEXT NOT NULL,
      terminal TEXT, terminal_at INTEGER,
      PRIMARY KEY (issue_key, repo, number)
    ) STRICT;
    CREATE INDEX pulls_credit_project ON pulls_credit (project, repo, number);
    CREATE INDEX pulls_credit_pull ON pulls_credit (repo, number, issue_key);
    CREATE TABLE pulls_snapshot (
      repo TEXT NOT NULL, number INTEGER NOT NULL, id TEXT NOT NULL, title TEXT, search TEXT NOT NULL,
      state TEXT NOT NULL, updated INTEGER, received INTEGER NOT NULL, head_sha TEXT,
      PRIMARY KEY (repo, number, received, id)
    ) STRICT;
    CREATE TABLE pulls_event (
      repo TEXT NOT NULL, number INTEGER NOT NULL, id TEXT NOT NULL, kind TEXT NOT NULL,
      label TEXT NOT NULL, outcome TEXT, native INTEGER, received INTEGER NOT NULL,
      visible INTEGER NOT NULL, until INTEGER, revision TEXT, url TEXT, run_id TEXT, attempt INTEGER,
      PRIMARY KEY (repo, number, id, visible)
    ) STRICT;
    CREATE INDEX pulls_event_timeline ON pulls_event (repo, number, coalesce(native, received), id);
    CREATE INDEX pulls_event_arrival ON pulls_event (visible);
    CREATE INDEX pulls_event_superseded ON pulls_event (until) WHERE until IS NOT NULL;
    CREATE INDEX pulls_event_decision ON pulls_event (repo, number) WHERE kind = 'decision';
    CREATE INDEX pulls_event_failure ON pulls_event (repo, number, revision)
      WHERE kind IN ('attempt', 'job') AND outcome IN (${failed});
    CREATE TABLE pulls_queue (
      repo TEXT NOT NULL, number INTEGER NOT NULL, id TEXT NOT NULL, action TEXT NOT NULL,
      reason TEXT NOT NULL, native INTEGER, received INTEGER NOT NULL,
      PRIMARY KEY (repo, number, received, id)
    ) STRICT;
    CREATE TABLE pulls_pull (
      repo TEXT NOT NULL, number INTEGER NOT NULL, title TEXT, search TEXT NOT NULL,
      state TEXT NOT NULL, updated INTEGER, decision TEXT,
      github_state TEXT NOT NULL, github_updated INTEGER,
      status_seen INTEGER, review_seen INTEGER, attempt_seen INTEGER, job_seen INTEGER,
      unresolved_seen INTEGER, changed_at INTEGER NOT NULL,
      ev_reviews INTEGER NOT NULL, ev_decisions INTEGER NOT NULL, ev_attempts INTEGER NOT NULL,
      ev_requests INTEGER NOT NULL, ev_jobs INTEGER NOT NULL, ev_records INTEGER NOT NULL,
      merged_at INTEGER, github_head TEXT, github_merged_at INTEGER,
      hold_kind TEXT, hold_label TEXT, hold_outcome TEXT, hold_at INTEGER, hold_received INTEGER,
      hold_url TEXT,
      PRIMARY KEY (repo, number)
    ) STRICT;
    CREATE TABLE pulls_bucket (
      repo TEXT NOT NULL, number INTEGER NOT NULL, hour INTEGER NOT NULL,
      visible_hour INTEGER NOT NULL, until_hour INTEGER,
      ${metricNames.map((name) => `${name} INTEGER NOT NULL`).join(", ")}
    ) STRICT;
    CREATE INDEX pulls_bucket_pull ON pulls_bucket (repo, number, hour);
    CREATE TABLE pulls_window (
      repo TEXT NOT NULL, number INTEGER NOT NULL, hours INTEGER NOT NULL,
      ${metricNames.map((name) => `${name} INTEGER NOT NULL`).join(", ")},
      PRIMARY KEY (repo, number, hours)
    ) STRICT;
  `,
  },
];

/**
 * Latest GitHub pull request state at a cutoff: the newest native update wins, then the newest
 * receipt.
 */
export const snapshotOrder = "coalesce(ps.updated, ps.received) DESC, ps.received DESC, ps.id DESC";

const failedDequeues = ["MERGE_CONFLICT", "CI_FAILURE", "CI_TIMEOUT", "INVALID_MERGE_COMMIT"]
  .map((reason) => `'${reason}'`)
  .join(", ");

const visibleAt = (alias: string) =>
  `${alias}.visible <= $observed AND (${alias}.until IS NULL OR ${alias}.until > $observed)`;

/**
 * CTE `holds(repo, number, kind, label, outcome, at, received, url)`: for each pull request in CTE
 * `<targets>(repo, number, head)`, the record visible at cutoff `$observed` that holds it, of
 * those that do the one with the latest native time, else receipt time.
 * - check: a failed or timed-out workflow attempt or job on the head SHA.
 * - review: a change request with no later approval by its reviewer and no dismissal.
 * - queue: the latest queue action, when it is a failed dequeue or a disabled auto-merge on an
 *   open pull request. It has no native time: a delivery's `updated_at` is the pull request's
 *   last update, not the time of the action.
 */
export function holdsSql(targets: string) {
  return `hold_candidates AS (
    SELECT t.repo, t.number, 'check' AS kind, e.label, e.outcome, e.native AS at, e.received, e.url
    FROM ${targets} t CROSS JOIN pulls_event e INDEXED BY pulls_event_failure
      ON e.repo = t.repo AND e.number = t.number AND e.revision = t.head
    WHERE e.kind IN ('attempt', 'job') AND e.outcome IN (${failed}) AND ${visibleAt("e")}
    UNION ALL
    SELECT t.repo, t.number, 'review', d.label, d.outcome, d.native, d.received, d.url
    FROM ${targets} t CROSS JOIN pulls_event d INDEXED BY pulls_event_decision
      ON d.repo = t.repo AND d.number = t.number
    WHERE d.kind = 'decision' AND d.outcome = 'changes_requested' AND ${visibleAt("d")}
      AND NOT EXISTS (SELECT 1 FROM pulls_event x INDEXED BY pulls_event_decision
        WHERE x.repo = d.repo AND x.number = d.number AND x.kind = 'decision' AND ${visibleAt("x")}
          AND (x.id = 'dismissal:' || substr(d.id, length('decision:') + 1)
            OR (x.outcome = 'approved' AND x.label = d.label
              AND coalesce(x.native, x.received) > coalesce(d.native, d.received))))
    UNION ALL
    SELECT t.repo, t.number, 'queue', q.reason, q.action, NULL, q.received,
      'https://github.com/' || t.repo || '/pull/' || t.number
    FROM ${targets} t CROSS JOIN pulls_queue q ON q.rowid = (SELECT l.rowid FROM pulls_queue l
      WHERE l.repo = t.repo AND l.number = t.number AND l.received <= $observed
      ORDER BY coalesce(l.native, l.received) DESC, l.received DESC, l.id DESC LIMIT 1)
    WHERE (q.action = 'dequeued' AND q.reason IN (${failedDequeues}))
      OR (q.action = 'auto_merge_disabled' AND q.reason != 'Pull request was closed')
  ), holds AS MATERIALIZED (
    SELECT repo, number, kind, label, outcome, at, received, url FROM (
      SELECT *, row_number() OVER (PARTITION BY repo, number
        ORDER BY coalesce(at, received) DESC, received DESC, kind, label, url) AS place
      FROM hold_candidates
    ) WHERE place = 1
  )`;
}

export type PreparedCut = { generation: string; captured: number; to: number; observedAt: number };

/**
 * Write the prepared Pulls tables for a generation, after its credit, snapshot, event and queue
 * rows: the cut, each pull request's summary, hold and hourly unit counts (for every credited pull
 * request, or only for those given), and the rolling-window totals for every pull request. Call
 * inside the publish transaction.
 */
export function preparePulls(
  db: Database,
  cut: PreparedCut,
  pulls: "all" | Iterable<{ repo: string; number: number }>
) {
  const one = (alias: string) =>
    pulls === "all" ? "" : `AND ${alias}.repo = $repo AND ${alias}.number = $number`;
  // GitHub delivers a merge's closing receipt with the merge time, so the census wins a tie.
  const census = `(p.terminal IS NOT NULL AND p.terminal_at <= $observed
    AND (g.rowid IS NULL OR p.terminal_at >= coalesce(g.updated, g.received)))`;
  const state = `CASE WHEN ${census} THEN p.terminal ELSE coalesce(g.state, 'unknown') END`;
  const pullSql = `INSERT INTO pulls_pull (repo, number, title, search, state, updated, decision,
      github_state, github_updated, status_seen, review_seen, attempt_seen, job_seen,
      unresolved_seen, changed_at, ${evidence.map(([name]) => name).join(", ")},
      merged_at, github_head, github_merged_at)
    SELECT p.repo, p.number, g.title, coalesce(g.search, lower(p.repo || '#' || p.number)),
      ${state},
      CASE WHEN ${census} THEN p.terminal_at ELSE g.updated END,
      (SELECT CASE WHEN d.native IS NOT NULL THEN d.outcome END FROM pulls_event d
        WHERE d.repo = p.repo AND d.number = p.number AND d.kind = 'decision' AND d.until IS NULL
        ORDER BY coalesce(d.native, d.received) DESC, d.received DESC, d.id DESC LIMIT 1),
      coalesce(g.state, 'unknown'), g.updated,
      (SELECT max(received) FROM pulls_snapshot x WHERE x.repo = p.repo AND x.number = p.number),
      a.review_seen, a.attempt_seen, a.job_seen, a.unresolved_seen,
      max(coalesce((SELECT max(max(v.visible, coalesce(v.until, 0))) FROM pulls_event v
        WHERE v.repo = p.repo AND v.number = p.number), 0),
        coalesce((SELECT max(received) FROM pulls_snapshot y
          WHERE y.repo = p.repo AND y.number = p.number), 0),
        coalesce((SELECT max(received) FROM pulls_queue z
          WHERE z.repo = p.repo AND z.number = p.number), 0)),
      ${evidence.map(([name]) => `coalesce(a.${name}, 0)`).join(", ")},
      CASE WHEN ${state} = 'merged' THEN CASE WHEN p.terminal = 'merged' AND p.terminal_at <= $observed
        THEN p.terminal_at ELSE m.first END END,
      g.head_sha, m.first
    FROM (
      SELECT c.repo, c.number, max(c.terminal) AS terminal, max(c.terminal_at) AS terminal_at
      FROM pulls_credit c WHERE 1 ${one("c")} GROUP BY c.repo, c.number
    ) p
    LEFT JOIN pulls_snapshot g ON g.rowid = (SELECT ps.rowid FROM pulls_snapshot ps
      WHERE ps.repo = p.repo AND ps.number = p.number ORDER BY ${snapshotOrder} LIMIT 1)
    LEFT JOIN (
      SELECT x.repo, x.number, min(coalesce(x.updated, x.received)) AS first FROM pulls_snapshot x
      WHERE x.state = 'merged' ${one("x")} GROUP BY x.repo, x.number
    ) m ON m.repo = p.repo AND m.number = p.number
    LEFT JOIN (
      SELECT e.repo, e.number, ${aggregates(evidenceFilters)},
        max(e.received) FILTER (WHERE e.kind IN ('review', 'decision')) AS review_seen,
        max(e.received) FILTER (WHERE e.kind IN ('attempt', 'request')) AS attempt_seen,
        max(e.received) FILTER (WHERE e.kind = 'job') AS job_seen,
        max(e.received) FILTER (WHERE e.kind = 'unresolved' OR e.native IS NULL) AS unresolved_seen
      FROM pulls_event e WHERE e.until IS NULL ${one("e")}
      GROUP BY e.repo, e.number
    ) a ON a.repo = p.repo AND a.number = p.number`;
  const bucketSql = `INSERT INTO pulls_bucket
    SELECT e.repo, e.number, coalesce(e.native, e.received) / ${hourMs}, e.visible / ${hourMs},
      e.until / ${hourMs}, ${aggregates(metrics)}
    FROM pulls_event e WHERE 1 ${one("e")}
    GROUP BY 1, 2, 3, 4, 5`;
  const holdSql = `WITH targets AS MATERIALIZED (
      SELECT repo, number, github_head AS head FROM pulls_pull WHERE 1 ${one("pulls_pull")}
    ), ${holdsSql("targets")}
    UPDATE pulls_pull SET hold_kind = h.kind, hold_label = h.label, hold_outcome = h.outcome,
      hold_at = h.at, hold_received = h.received, hold_url = h.url
    FROM holds h WHERE pulls_pull.repo = h.repo AND pulls_pull.number = h.number`;
  db.run("DELETE FROM pulls_cut");
  db.query("INSERT INTO pulls_cut VALUES (?, ?, ?)").run(cut.generation, cut.captured, cut.to);
  if (pulls === "all") {
    db.run("DELETE FROM pulls_pull");
    db.run("DELETE FROM pulls_bucket");
    db.query(pullSql).run({ observed: cut.observedAt });
    db.query(holdSql).run({ observed: cut.observedAt });
    db.run(bucketSql);
  } else {
    const removePull = db.query("DELETE FROM pulls_pull WHERE repo = $repo AND number = $number");
    const removeBuckets = db.query(
      "DELETE FROM pulls_bucket WHERE repo = $repo AND number = $number"
    );
    const insertPull = db.query(pullSql);
    const updateHold = db.query(holdSql);
    const insertBuckets = db.query(bucketSql);
    for (const { repo, number } of pulls) {
      removePull.run({ repo, number });
      removeBuckets.run({ repo, number });
      insertPull.run({ repo, number, observed: cut.observedAt });
      updateHold.run({ repo, number, observed: cut.observedAt });
      insertBuckets.run({ repo, number });
    }
  }
  db.run("DELETE FROM pulls_window");
  const window = db.query(`INSERT INTO pulls_window
    WITH selected AS (SELECT DISTINCT repo, number FROM pulls_credit), ${countsSql()}
    SELECT repo, number, $hours, ${metricNames.map((name) => `coalesce(${name}, 0)`).join(", ")}
    FROM counts`);
  for (const hours of rollingHours)
    window.run({ ...countBindings(cut.to - hours * hourMs, cut.to, cut.observedAt), hours });
}
