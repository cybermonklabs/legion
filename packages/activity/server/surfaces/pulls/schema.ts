import type { Database } from "bun:sqlite";
import type { Migration } from "../../model";
import type { Bindings } from "../../selection";
import { unfinishedJobStatuses } from "./contract";
import {
  aggregates,
  cellRowsSql,
  evidence,
  failed,
  forms,
  knownAt,
  packCells,
  receiptSources,
  unknownAt,
} from "./counts";

/** The name the core keeps the Pulls surface's preparation under. */
export const pullsSurface = "pulls";

export const pullsJobCompletionVersion = 2;
export const pullsReviewWriteVersion = 3;

/** Eligibility rules used to prepare both the newest receipt map and loaded units. */
export const pullsEligibilityVersion = pullsReviewWriteVersion;

/**
 * Whether queue action `q` holds a pull request: a dequeue for a merge conflict, a CI failure or
 * timeout, or an invalid merge commit, or an auto-merge disable for a reason other than the pull
 * request closing.
 */
export const failedQueueAction = (q: string) => `((${q}.action = 'dequeued'
    AND ${q}.reason IN ('MERGE_CONFLICT', 'CI_FAILURE', 'CI_TIMEOUT', 'INVALID_MERGE_COMMIT'))
  OR (${q}.action = 'auto_merge_disabled' AND ${q}.reason != 'Pull request was closed'))`;

const evidenceNames = evidence.map(([name]) => name);
const receiptSourceNames = receiptSources.map(([name]) => name);
const holdFields = [
  ["kind", "TEXT"],
  ["label", "TEXT"],
  ["outcome", "TEXT"],
  ["at", "INTEGER"],
  ["received", "INTEGER"],
  ["event_kind", "TEXT"],
  ["event_id", "TEXT"],
  ["run_id", "TEXT"],
  ["attempt", "INTEGER"],
] as const;
const holdColumns = holdFields.map(([name]) => `hold_${name}`).join(", ");

/**
 * `pulls_event` holds one row per kept receipt of a unit, clustered by pull request and event
 * time: `timeline` is the native time, or the receipt time when `undated` is 1. `pulls_pull`
 * holds each pull request's values at the generation cutoff, its hold then (`hold_*`, as
 * `holdsSql`) and its cells (`cellRowsSql`); `loaded` is 1 once the refresh has read its receipts.
 */
export const migrations: readonly Migration[] = [
  {
    id: "pulls.001",
    sql: `
    CREATE TABLE pulls_cut (generation TEXT PRIMARY KEY, captured INTEGER NOT NULL) STRICT;
    CREATE TABLE pulls_credit (
      issue_key TEXT NOT NULL, repo TEXT NOT NULL, number INTEGER NOT NULL, project TEXT NOT NULL,
      terminal TEXT, terminal_at INTEGER,
      PRIMARY KEY (issue_key, repo, number)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX pulls_credit_project ON pulls_credit (project, repo, number);
    CREATE INDEX pulls_credit_pull ON pulls_credit (repo, number);
    CREATE TABLE pulls_snapshot (
      repo TEXT NOT NULL, number INTEGER NOT NULL, received INTEGER NOT NULL, id TEXT NOT NULL,
      updated INTEGER, merged_at INTEGER, state TEXT NOT NULL, head_sha TEXT, title TEXT,
      search TEXT NOT NULL,
      PRIMARY KEY (repo, number, received, id)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE pulls_event (
      repo TEXT NOT NULL, number INTEGER NOT NULL, undated INTEGER NOT NULL,
      timeline INTEGER NOT NULL, id TEXT NOT NULL, visible INTEGER NOT NULL,
      received INTEGER NOT NULL, until INTEGER, unknown_from INTEGER, kind TEXT NOT NULL,
      label TEXT NOT NULL, outcome TEXT, revision TEXT, run_id TEXT, attempt INTEGER,
      PRIMARY KEY (repo, number, undated, timeline DESC, id, visible)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX pulls_event_decision ON pulls_event (repo, number) WHERE kind = 'decision';
    CREATE INDEX pulls_event_failure ON pulls_event (repo, number, revision)
      WHERE kind IN ('attempt', 'job') AND outcome IN (${failed});
    CREATE INDEX pulls_event_attempt ON pulls_event (repo, number, run_id, attempt)
      WHERE kind IN ('attempt', 'request');
    CREATE TABLE pulls_queue (
      repo TEXT NOT NULL, number INTEGER NOT NULL, received INTEGER NOT NULL, id TEXT NOT NULL,
      action TEXT NOT NULL, reason TEXT NOT NULL, native INTEGER,
      PRIMARY KEY (repo, number, received, id)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE pulls_pull (
      repo TEXT NOT NULL, number INTEGER NOT NULL, title TEXT, search TEXT NOT NULL,
      state TEXT NOT NULL, updated INTEGER, merged_at INTEGER, decision TEXT,
      github_state TEXT NOT NULL, github_updated INTEGER, github_head TEXT, github_merged_at INTEGER,
      changed_at INTEGER NOT NULL, status_from INTEGER, status_seen INTEGER, decided_from INTEGER,
      ${receiptSourceNames.map((name) => `${name} INTEGER`).join(", ")},
      ${evidenceNames.map((name) => `${name} INTEGER`).join(", ")},
      loaded INTEGER NOT NULL,
      ${holdFields.map(([name, type]) => `hold_${name} ${type}`).join(", ")},
      cells BLOB,
      PRIMARY KEY (repo, number)
    ) STRICT;
    CREATE TABLE pulls_load (
      repo TEXT NOT NULL, number INTEGER NOT NULL, window_from INTEGER NOT NULL, earliest INTEGER,
      PRIMARY KEY (repo, number)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX pulls_load_earliest ON pulls_load (earliest) WHERE earliest IS NOT NULL;
  `,
  },
  {
    id: "pulls.002",
    sql: `
    CREATE TABLE pulls_behind (
      repo TEXT NOT NULL, number INTEGER NOT NULL, changed_at INTEGER NOT NULL,
      PRIMARY KEY (repo, number)
    ) WITHOUT ROWID, STRICT;
  `,
  },
  {
    // The newest receipt of each credited pull request at the cutoff `pulls_newest_cut` names, as
    // the last kept write read it: the next refresh reads again only the pull requests changed
    // since that cutoff.
    id: "pulls.003",
    sql: `
    CREATE TABLE pulls_newest (
      repo TEXT NOT NULL, number INTEGER NOT NULL, newest INTEGER,
      PRIMARY KEY (repo, number)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE pulls_newest_cut (
      singleton INTEGER PRIMARY KEY CHECK (singleton = 1), observed_at INTEGER NOT NULL
    ) STRICT;
  `,
  },
  {
    id: "pulls.004",
    sql: `ALTER TABLE pulls_newest_cut ADD COLUMN includes_checked_jobs INTEGER NOT NULL DEFAULT 0
      CHECK (includes_checked_jobs IN (0, 1));`,
  },
  {
    id: "pulls.005",
    sql: `
      ALTER TABLE pulls_newest_cut ADD COLUMN eligibility_version INTEGER NOT NULL DEFAULT 0;
      ALTER TABLE pulls_newest_cut ADD COLUMN window_from INTEGER;
      ALTER TABLE pulls_newest_cut ADD COLUMN window_to INTEGER;
      ALTER TABLE pulls_newest_cut ADD COLUMN history_revision INTEGER NOT NULL DEFAULT 0;
    `,
  },
  {
    id: "pulls.006",
    sql: `
      ALTER TABLE pulls_event ADD COLUMN started_at INTEGER;
      ALTER TABLE pulls_event ADD COLUMN available_at INTEGER;
      ALTER TABLE pulls_event ADD COLUMN unknown_until INTEGER;
      ALTER TABLE pulls_pull ADD COLUMN hold_started INTEGER;
      ALTER TABLE pulls_pull ADD COLUMN hold_available INTEGER;
    `,
  },
  {
    id: "pulls.007",
    sql: `
      CREATE TABLE pulls_review_rest (
        repo TEXT NOT NULL, number INTEGER NOT NULL, review_id TEXT NOT NULL,
        reviewed_commit TEXT NOT NULL, submitted_at TEXT NOT NULL, observed_at INTEGER NOT NULL,
        PRIMARY KEY (repo, number, review_id)
      ) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "pulls.008",
    sql: "ALTER TABLE pulls_pull ADD COLUMN decided_through INTEGER;",
  },
];

/** The number of history parts committed against the saved Pulls scope. */
export function pullsHistoryRevision(db: Database) {
  return (
    db
      .query<{ revision: number }, []>("SELECT history_revision AS revision FROM pulls_newest_cut")
      .get()?.revision ?? 0
  );
}

const firstMerged = (pull: string) => `(SELECT min(m.merged_at) FROM pulls_snapshot m
  WHERE m.repo = ${pull}.repo AND m.number = ${pull}.number AND m.received <= $observed
    AND m.state = 'merged')`;

/**
 * CTE `<cte>(repo, number, title, search, state, updated, received, head)`: for each pull request
 * in CTE `<selection>(repo, number)`, the GitHub pull state in force at cutoff `$observed`, the
 * receipt with the newest native update, then the newest receipt. A pull request with no state
 * receipt has state `unknown`.
 */
export function snapshotsAt(selection: string, cte: string) {
  return `${cte} AS MATERIALIZED (
    SELECT s.repo, s.number, h.title, coalesce(h.search, lower(s.repo || '#' || s.number)) AS search,
      coalesce(h.state, 'unknown') AS state, h.updated, h.received, h.head_sha AS head
    FROM ${selection} s LEFT JOIN pulls_snapshot h ON h.repo = s.repo AND h.number = s.number
      AND (h.received, h.id) = (SELECT x.received, x.id FROM pulls_snapshot x
        WHERE x.repo = s.repo AND x.number = s.number AND x.received <= $observed
        ORDER BY coalesce(x.updated, x.received) DESC, x.received DESC, x.id DESC LIMIT 1)
  )`;
}

/** The review a decision row names, from its `<kind>:<review>` ID. */
const reviewOf = (d: string) => `substr(${d}.id, instr(${d}.id, ':'))`;

/** Whether a dismissal visible at cutoff `$observed` names the review of decision row `d`. */
const dismissedAt = (
  d: string
) => `EXISTS (SELECT 1 FROM pulls_event x INDEXED BY pulls_event_decision
  WHERE x.repo = ${d}.repo AND x.number = ${d}.number AND x.kind = 'decision'
    AND x.outcome = 'dismissed' AND ${reviewOf("x")} = ${reviewOf(d)} AND ${knownAt("x")})`;

/**
 * CTE `<cte>(repo, number, decision)`: for each pull request in CTE `<selection>(repo, number)`,
 * its review decision at cutoff `$observed`. A dismissal cancels only the review it names, so the
 * decision is the newest approval or change request, by native time then receipt, of a review that
 * no visible dismissal names. With none of those and a visible dismissal it is `unknown`, and with
 * no decision record at all it is null.
 */
export function decisionsAt(selection: string, cte: string) {
  return `${cte} AS MATERIALIZED (
    SELECT s.repo, s.number, coalesce(
        (SELECT d.outcome FROM pulls_event d INDEXED BY pulls_event_decision
          WHERE d.repo = s.repo AND d.number = s.number AND d.kind = 'decision'
            AND d.outcome IN ('approved', 'changes_requested') AND ${knownAt("d")}
            AND NOT ${dismissedAt("d")}
          ORDER BY d.timeline DESC, d.received DESC, d.id DESC LIMIT 1),
        (SELECT 'unknown' FROM pulls_event x INDEXED BY pulls_event_decision
          WHERE x.repo = s.repo AND x.number = s.number AND x.kind = 'decision'
            AND x.outcome = 'dismissed' AND ${knownAt("x")} LIMIT 1)
      ) AS decision
    FROM ${selection} s
  )`;
}

/** CTE `<cte>(repo, number)` of the pull requests in JSON array `$<name>` of `[repo, number]`. */
export const pullsIn = (cte: string, name: string) =>
  `${cte} AS (SELECT value ->> 0 AS repo, value ->> 1 AS number FROM json_each($${name}))`;

/**
 * For each pull request in JSON array `$pulls`: its GitHub pull state at cutoff `$observed` (as
 * `snapshotsAt`) and, with `merged`, the merge time its merged state receipts then record.
 */
export function statesAtSql(merged: boolean) {
  return `WITH ${pullsIn("found", "pulls")}, ${snapshotsAt("found", "states")}
    SELECT s.*, ${merged ? firstMerged("s") : "NULL"} AS merged FROM states s`;
}

/** For each pull request in JSON array `$pulls`: its newest pull state receipt at cutoff `$observed`. */
export const statusSeenAtSql = `WITH ${pullsIn("found", "pulls")}
  SELECT f.repo, f.number, (SELECT max(x.received) FROM pulls_snapshot x
      WHERE x.repo = f.repo AND x.number = f.number AND x.received <= $observed) AS seen
  FROM found f`;

/** For each pull request in JSON array `$pulls`: its decision at cutoff `$observed` (as `decisionsAt`). */
export const decisionsAtSql = `WITH ${pullsIn("found", "pulls")}, ${decisionsAt("found", "decisions")}
  SELECT * FROM decisions`;

const unfinishedJobs = ["", ...unfinishedJobStatuses].map((status) => `'${status}'`).join(", ");
export const legacyTerminalJob = (e: string) =>
  `(${e}.undated = 0 AND ${e}.kind = 'job' AND ${e}.outcome NOT IN (${unfinishedJobs}))`;

/**
 * CTE `holds(repo, number, kind, label, outcome, at, received, event_kind, event_id, run_id,
 * attempt)`: for each pull request in CTE `<targets>(repo, number, head)`, the record visible at
 * cutoff `$observed` that holds it, of those that do the one with the latest native time, else
 * receipt time. `event_*`, `run_id` and `attempt` name the event row of a check or review hold.
 * - check: a failed or timed-out workflow attempt or job on the head SHA, of the newest attempt
 *   of its run visible at the cutoff. An unknown version has no outcome, so it holds nothing.
 * - review: a change request with no later approval by its reviewer and no dismissal.
 * - queue: the latest queue action, when it is a failed dequeue or a disabled auto-merge. It has
 *   no native time: a delivery's `updated_at` is the pull request's last update, not the time of
 *   the action.
 */
export function holdsSql(
  targets: string,
  { reviewWritesUnknown = false, jobCompletionKnown = true } = {}
) {
  const at = (alias: string) => `CASE WHEN ${alias}.undated = 0 THEN ${alias}.timeline END`;
  const checkAt = jobCompletionKnown
    ? at("e")
    : `CASE WHEN ${legacyTerminalJob("e")} THEN NULL ELSE ${at("e")} END`;
  const laterApproval = (d: string) => `EXISTS (SELECT 1 FROM pulls_event x
    INDEXED BY pulls_event_decision
    WHERE x.repo = ${d}.repo AND x.number = ${d}.number AND x.kind = 'decision'
      AND x.outcome = 'approved' AND x.label = ${d}.label AND x.timeline > ${d}.timeline
      AND ${knownAt("x")})`;
  return `hold_candidates AS (
    SELECT t.repo, t.number, 'check' AS kind, e.label, e.outcome, ${checkAt} AS at, e.received,
      e.kind AS event_kind, e.id AS event_id, e.run_id, e.attempt,
      e.started_at AS started, e.available_at AS available
    FROM ${targets} t CROSS JOIN pulls_event e INDEXED BY pulls_event_failure
      ON e.repo = t.repo AND e.number = t.number AND e.revision = t.head
    WHERE e.kind IN ('attempt', 'job') AND e.outcome IN (${failed}) AND ${knownAt("e")}
      AND (e.id NOT GLOB 'check:*' OR e.run_id IS NOT NULL)
      AND NOT EXISTS (SELECT 1 FROM pulls_event n INDEXED BY pulls_event_attempt
        WHERE n.repo = e.repo AND n.number = e.number AND n.run_id = e.run_id
          AND n.attempt > e.attempt AND n.kind IN ('attempt', 'request')
          AND (${knownAt("n")} OR ${unknownAt("n")}))
    ${
      reviewWritesUnknown
        ? ""
        : `UNION ALL
    SELECT t.repo, t.number, 'review', d.label, d.outcome, ${at("d")}, d.received, d.kind, d.id,
      NULL, NULL, NULL, NULL
    FROM ${targets} t CROSS JOIN pulls_event d INDEXED BY pulls_event_decision
      ON d.repo = t.repo AND d.number = t.number
    WHERE d.kind = 'decision' AND d.outcome = 'changes_requested' AND ${knownAt("d")}
      AND NOT ${dismissedAt("d")} AND NOT ${laterApproval("d")}`
    }
    UNION ALL
    SELECT t.repo, t.number, 'queue', q.reason, q.action, NULL, q.received,
      NULL, NULL, NULL, NULL, NULL, NULL
    FROM ${targets} t JOIN pulls_queue q ON q.repo = t.repo AND q.number = t.number
      AND (q.received, q.id) = (SELECT l.received, l.id FROM pulls_queue l
        WHERE l.repo = t.repo AND l.number = t.number AND l.received <= $observed
        ORDER BY coalesce(l.native, l.received) DESC, l.received DESC, l.id DESC LIMIT 1)
    WHERE ${failedQueueAction("q")}
  ), holds AS MATERIALIZED (
    SELECT * FROM (
      SELECT *, row_number() OVER (PARTITION BY repo, number
        ORDER BY coalesce(at, received) DESC, received DESC, kind, label, event_id) AS place
      FROM hold_candidates
    ) WHERE place = 1
  )`;
}

/**
 * The hold columns of a `pulls_pull` row: no hold, or the hold at the generation cutoff that
 * `preparePulls` prepared, as a row of `holds` (`holdsSql`).
 */
export type PreparedHold =
  | { hold_kind: null }
  | {
      hold_kind: "check" | "review" | "queue";
      hold_label: string;
      hold_outcome: string;
      hold_at: number | null;
      hold_received: number;
      hold_event_kind: "decision" | "attempt" | "job" | null;
      hold_event_id: string | null;
      hold_run_id: string | null;
      hold_attempt: number | null;
      hold_started: number | null;
      hold_available: number | null;
    };

export type PreparedCut = { generation: string; captured: number; observedAt: number };

/**
 * Write the prepared Pulls tables for a generation, after its credit, snapshot, event, queue and
 * load rows: the cut, and each pull request's values at the generation cutoff with its hold then
 * and its cells (for every credited pull request, or only for those given, in one pass over them).
 * Call inside the publish transaction.
 */
export function preparePulls(
  db: Database,
  cut: PreparedCut,
  pulls: "all" | Iterable<{ repo: string; number: number }>
) {
  const all = pulls === "all";
  const targets = `targets AS MATERIALIZED (
    SELECT DISTINCT value ->> 0 AS repo, value ->> 1 AS number FROM json_each($pulls))`;
  const credits = all
    ? "pulls_credit c"
    : `targets t CROSS JOIN pulls_credit c INDEXED BY pulls_credit_pull
      ON c.repo = t.repo AND c.number = t.number`;
  const events = all
    ? "pulls_event e"
    : "targets t CROSS JOIN pulls_event e ON e.repo = t.repo AND e.number = t.number";
  const census = `(c.terminal IS NOT NULL AND c.terminal_at <= $observed
    AND (h.received IS NULL OR c.terminal_at >= coalesce(h.updated, h.received)))`;
  const state = `CASE WHEN ${census} THEN c.terminal ELSE h.state END`;
  const pullSql = `INSERT INTO pulls_pull (repo, number, title, search, state, updated, merged_at,
      decision, github_state, github_updated, github_head, github_merged_at, changed_at,
      status_from, status_seen, decided_from, decided_through, ${receiptSourceNames.join(", ")},
      ${evidenceNames.join(", ")}, loaded)
    WITH ${all ? "" : `${targets}, `}credited AS MATERIALIZED (
      SELECT c.repo, c.number,
        CASE WHEN max(c.terminal = 'merged') THEN 'merged' WHEN max(c.terminal = 'closed') THEN 'closed'
        END AS terminal, max(c.terminal_at) AS terminal_at
      FROM ${credits} GROUP BY c.repo, c.number
    ), ${snapshotsAt("credited", "states")}, ${decisionsAt("credited", "decisions")},
    statuses AS (
      SELECT s.repo, s.number, min(s.received) AS first, max(s.received) AS seen
      FROM credited c JOIN pulls_snapshot s ON s.repo = c.repo AND s.number = c.number
      GROUP BY s.repo, s.number
    ), actions AS (
      SELECT q.repo, q.number, max(q.received) AS seen
      FROM credited c JOIN pulls_queue q ON q.repo = c.repo AND q.number = c.number
      GROUP BY q.repo, q.number
    ), records AS (
      SELECT f.repo, f.number, ${aggregates(evidence, "min(f.start)")},
        ${aggregates(receiptSources, "max(f.receipt)")}, max(max(f.start, coalesce(f.stop, 0))) AS changed,
        min(f.start) FILTER (WHERE f.kind = 'decision') AS decided,
        max(f.start) FILTER (WHERE f.kind = 'decision') AS last_decision
      FROM (${forms(events)}) f GROUP BY f.repo, f.number
    )
    SELECT c.repo, c.number, h.title, h.search, ${state},
      CASE WHEN ${census} THEN c.terminal_at ELSE h.updated END,
      CASE WHEN ${state} = 'merged' THEN CASE WHEN c.terminal = 'merged' AND c.terminal_at <= $observed
        THEN c.terminal_at ELSE ${firstMerged("c")} END END,
      d.decision, h.state, h.updated, h.head, ${firstMerged("c")},
      max(coalesce(r.changed, 0), coalesce(s.seen, 0), coalesce(q.seen, 0)), s.first, s.seen,
      r.decided, r.last_decision, ${[...receiptSourceNames, ...evidenceNames].map((name) => `r.${name}`).join(", ")},
      EXISTS (SELECT 1 FROM pulls_load l WHERE l.repo = c.repo AND l.number = c.number)
    FROM credited c JOIN states h ON h.repo = c.repo AND h.number = c.number
    LEFT JOIN decisions d ON d.repo = c.repo AND d.number = c.number
    LEFT JOIN statuses s ON s.repo = c.repo AND s.number = c.number
    LEFT JOIN actions q ON q.repo = c.repo AND q.number = c.number
    LEFT JOIN records r ON r.repo = c.repo AND r.number = c.number`;
  const holdSql = `WITH ${all ? "" : `${targets}, `}open_pulls AS MATERIALIZED (
      SELECT p.repo, p.number, p.github_head AS head
      FROM ${all ? "pulls_pull p" : "targets t JOIN pulls_pull p ON p.repo = t.repo AND p.number = t.number"}
      WHERE p.github_state IN ('open', 'draft')
    ), ${holdsSql("open_pulls")}
    UPDATE pulls_pull SET (${holdColumns}, hold_started, hold_available) =
      (${holdFields.map(([name]) => `h.${name}`).join(", ")}, h.started, h.available)
    FROM holds h WHERE pulls_pull.repo = h.repo AND pulls_pull.number = h.number`;
  db.run("DELETE FROM pulls_cut");
  db.query("INSERT INTO pulls_cut (generation, captured) VALUES (?, ?)").run(
    cut.generation,
    cut.captured
  );
  const observed = cut.observedAt;
  const writeCells = db.query("UPDATE pulls_pull SET cells = ? WHERE repo = ? AND number = ?");
  const storeCells = (rows: readonly unknown[][]) => {
    let start = 0;
    for (let end = 1; end <= rows.length; end++) {
      const [repo, number] = rows[start] as [string, number];
      const next = rows[end];
      if (next && next[0] === repo && next[1] === number) continue;
      writeCells.run(
        packCells(rows.slice(start, end).map((row) => row.slice(2) as (number | null)[])),
        repo,
        number
      );
      start = end;
    }
  };
  if (all) {
    db.run("DELETE FROM pulls_pull");
    db.query(pullSql).run({ observed });
    db.query(holdSql).run({ observed });
    storeCells(db.query(cellRowsSql()).values());
    return;
  }
  const set = [...pulls].map(({ repo, number }) => [repo, number] as const);
  if (set.length === 0) return;
  const removePull = db.query("DELETE FROM pulls_pull WHERE repo = ? AND number = ?");
  for (const [repo, number] of set) removePull.run(repo, number);
  const bindings: Bindings = { pulls: JSON.stringify(set) };
  db.query(pullSql).run({ ...bindings, observed });
  db.query(holdSql).run({ ...bindings, observed });
  storeCells(db.query<unknown[], Bindings>(cellRowsSql(events, targets)).values(bindings));
}
