import type { Database } from "bun:sqlite";
import type { Migration } from "../../model";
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
      state TEXT NOT NULL, updated INTEGER, received INTEGER NOT NULL,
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
    CREATE TABLE pulls_pull (
      repo TEXT NOT NULL, number INTEGER NOT NULL, title TEXT, search TEXT NOT NULL,
      state TEXT NOT NULL, updated INTEGER, decision TEXT,
      github_state TEXT NOT NULL, github_updated INTEGER,
      status_seen INTEGER, review_seen INTEGER, attempt_seen INTEGER, job_seen INTEGER,
      unresolved_seen INTEGER, changed_at INTEGER NOT NULL,
      ev_reviews INTEGER NOT NULL, ev_decisions INTEGER NOT NULL, ev_attempts INTEGER NOT NULL,
      ev_requests INTEGER NOT NULL, ev_jobs INTEGER NOT NULL, ev_records INTEGER NOT NULL,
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

export type PreparedCut = { generation: string; captured: number; to: number; observedAt: number };

/**
 * Write the prepared Pulls tables for a generation, after its credit, snapshot and event rows:
 * the cut, each pull request's summary and hourly unit counts (for every credited pull request, or
 * only for those given), and the rolling-window totals for every pull request. Call inside the
 * publish transaction.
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
  const pullSql = `INSERT INTO pulls_pull
    SELECT p.repo, p.number, g.title, coalesce(g.search, lower(p.repo || '#' || p.number)),
      CASE WHEN ${census} THEN p.terminal ELSE coalesce(g.state, 'unknown') END,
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
          WHERE y.repo = p.repo AND y.number = p.number), 0)),
      ${evidence.map(([name]) => `coalesce(a.${name}, 0)`).join(", ")}
    FROM (
      SELECT c.repo, c.number, max(c.terminal) AS terminal, max(c.terminal_at) AS terminal_at
      FROM pulls_credit c WHERE 1 ${one("c")} GROUP BY c.repo, c.number
    ) p
    LEFT JOIN pulls_snapshot g ON g.rowid = (SELECT ps.rowid FROM pulls_snapshot ps
      WHERE ps.repo = p.repo AND ps.number = p.number ORDER BY ${snapshotOrder} LIMIT 1)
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
  db.run("DELETE FROM pulls_cut");
  db.query("INSERT INTO pulls_cut VALUES (?, ?, ?)").run(cut.generation, cut.captured, cut.to);
  if (pulls === "all") {
    db.run("DELETE FROM pulls_pull");
    db.run("DELETE FROM pulls_bucket");
    db.query(pullSql).run({ observed: cut.observedAt });
    db.run(bucketSql);
  } else {
    const removePull = db.query("DELETE FROM pulls_pull WHERE repo = $repo AND number = $number");
    const removeBuckets = db.query(
      "DELETE FROM pulls_bucket WHERE repo = $repo AND number = $number"
    );
    const insertPull = db.query(pullSql);
    const insertBuckets = db.query(bucketSql);
    for (const { repo, number } of pulls) {
      removePull.run({ repo, number });
      removeBuckets.run({ repo, number });
      insertPull.run({ repo, number, observed: cut.observedAt });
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
