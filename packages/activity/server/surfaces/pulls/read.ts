import type { Database } from "bun:sqlite";
import { type Coverage, pageSize, type Receipt } from "../../../shared/contract";
import { HttpError } from "../../http";
import { type Bindings, iso, type SelectionRead, scopeFilter } from "../../selection";
import type { PullCounts, PullEvent, PullRow, PullSort, pullOrderSchema } from "./contract";
import {
  countBindings,
  countsSql,
  evidenceNames,
  hourMs,
  metricNames,
  rollingHours,
} from "./counts";
import { snapshotOrder } from "./schema";

export type Filters = {
  q: string;
  state?: PullRow["state"];
  sort: PullSort;
  order: (typeof pullOrderSchema.options)[number];
};
export type ListPosition = [number | string | null, string, number];
export type EventPosition = [0 | 1, number, string];
type PullKey = { repo: string; number: number };

type Seen = {
  statusSeen: number | null;
  reviewSeen: number | null;
  attemptSeen: number | null;
  jobSeen: number | null;
  unresolvedSeen: number | null;
};
export type Summary = PullKey &
  Seen & {
    issues: string;
    title: string | null;
    state: PullRow["state"];
    updated: number | null;
    decision: PullRow["decision"];
    reviews: number | null;
    decisions: number | null;
    attempts: number | null;
    requests: number | null;
    jobs: number | null;
    unresolved: number | null;
    failedJobs: number | null;
    changesRequested: number | null;
    sortKey: ListPosition[0];
  };
type Stats = Seen & { total: number };

const timeline = "coalesce(e.native, e.received)";
const inWindow = `${timeline} >= $from AND ${timeline} < $to`;

/** Pull requests credited to an issue in the selection, with their credited issue keys. */
function selected({ receipt: { scope } }: SelectionRead, pull: PullKey | undefined) {
  const { sql } = scopeFilter(scope, { issue: "issue_key", project: "project" });
  return `scoped_credit AS MATERIALIZED (
      SELECT repo, number, issue_key FROM pulls_credit
      WHERE ${sql}${pull ? " AND repo = $repo AND number = $number" : ""}
    ), selected AS MATERIALIZED (
      SELECT repo, number, json_group_array(issue_key ORDER BY issue_key) AS issues
      FROM scoped_credit GROUP BY repo, number
    )`;
}

/** The generation's prepared cut: census read time and the end of its rolling windows. */
export type PulledCut = { captured: number; windowTo: number };

/**
 * CTE `counts` for the selection. A rolling window that ends at the generation's window end reads
 * the prepared window totals for each pull request with no record received or superseded after
 * the cutoff; only the others, and any other window, read hourly cells and exact edges.
 */
function counted(read: SelectionRead, observed: number, cut: PulledCut) {
  const hours = (read.to - read.from) / hourMs;
  const bindings = countBindings(read.from, read.to, observed);
  if (read.to !== cut.windowTo || !rollingHours.some((value) => value === hours))
    return { sql: countsSql(), bindings };
  const prepared = `SELECT s.repo, s.number, ${metricNames.map((name) => `w.${name}`).join(", ")},
        ${evidenceNames.map((name) => `p.${name}`).join(", ")}
      FROM selected s JOIN pulls_pull p ON p.repo = s.repo AND p.number = s.number
      LEFT JOIN pulls_window w ON w.repo = s.repo AND w.number = s.number AND w.hours = $hours`;
  if (observed === read.observedAt)
    return { sql: `counts AS (${prepared})`, bindings: { ...bindings, hours } };
  return {
    sql: `moved AS MATERIALIZED (
      SELECT s.repo, s.number FROM selected s JOIN pulls_pull p ON p.repo = s.repo AND p.number = s.number
      WHERE p.changed_at > $observed
    ), ${countsSql("moved", "moved_counts")}, counts AS (
      ${prepared} WHERE p.changed_at <= $observed
      UNION ALL SELECT * FROM moved_counts
    )`,
    bindings: { ...bindings, hours },
  };
}

const has = (column: string) => `coalesce(c.${column}, 0) > 0`;
const reviewed = `(${has("ev_reviews")} OR ${has("ev_decisions")})`;
const attempted = `(${has("ev_attempts")} OR ${has("ev_requests")})`;
const later = "p.status_seen > $observed";

/** The latest receipt of each source for a pull request at the cutoff, from `pulls_pull p` and `counts c`. */
function seenColumns(historical: boolean) {
  const seen = (column: string, condition: string) =>
    historical ? `CASE WHEN ${condition} THEN min(p.${column}, $observed) END` : `p.${column}`;
  const status = historical
    ? `CASE WHEN ${later} THEN (SELECT max(received) FROM pulls_snapshot y
        WHERE y.repo = p.repo AND y.number = p.number AND y.received <= $observed)
        ELSE p.status_seen END`
    : "p.status_seen";
  return `${status} AS statusSeen,
      ${seen("review_seen", reviewed)} AS reviewSeen,
      ${seen("attempt_seen", attempted)} AS attemptSeen,
      ${seen("job_seen", has("ev_jobs"))} AS jobSeen,
      ${seen("unresolved_seen", has("ev_records"))} AS unresolvedSeen`;
}

function summaries(historical: boolean) {
  const known = (condition: string, value: string) =>
    `CASE WHEN ${condition} THEN coalesce(c.${value}, 0) END`;
  const state = historical
    ? `CASE WHEN ${later} THEN h.title ELSE p.title END AS title,
      CASE WHEN ${later} THEN coalesce(h.search, lower(p.repo || '#' || p.number)) ELSE p.search END
        AS search,
      CASE WHEN ${later} THEN coalesce(h.state, 'unknown') ELSE p.github_state END AS state,
      CASE WHEN ${later} THEN h.updated ELSE p.github_updated END AS updated,
      CASE WHEN p.review_seen > $observed THEN (SELECT CASE WHEN d.native IS NOT NULL THEN d.outcome END
        FROM pulls_event d WHERE d.repo = p.repo AND d.number = p.number AND d.kind = 'decision'
          AND d.visible <= $observed AND (d.until IS NULL OR d.until > $observed)
        ORDER BY coalesce(d.native, d.received) DESC, d.received DESC, d.id DESC LIMIT 1)
        ELSE p.decision END AS decision`
    : "p.title, p.search, p.state, p.updated, p.decision";
  const historicalTitle = historical
    ? `LEFT JOIN pulls_snapshot h ON h.rowid = CASE WHEN ${later} THEN (SELECT ps.rowid
      FROM pulls_snapshot ps WHERE ps.repo = s.repo AND ps.number = s.number AND ps.received <= $observed
      ORDER BY ${snapshotOrder} LIMIT 1) END`
    : "";
  return `summaries AS MATERIALIZED (
    SELECT s.repo, s.number, s.issues, ${state},
      ${known(has("ev_reviews"), "reviews")} AS reviews,
      ${known(reviewed, "decisions")} AS decisions,
      ${known(reviewed, "changes_requested")} AS changesRequested,
      ${known(attempted, "attempts")} AS attempts,
      ${known(attempted, "requests")} AS requests,
      ${known(has("ev_jobs"), "jobs")} AS jobs,
      ${known(has("ev_jobs"), "failed_jobs")} AS failedJobs,
      ${known(has("ev_records"), "unresolved")} AS unresolved,
      ${seenColumns(historical)}
    FROM selected s JOIN pulls_pull p ON p.repo = s.repo AND p.number = s.number
    LEFT JOIN counts c ON c.repo = s.repo AND c.number = s.number
    ${historicalTitle}
  )`;
}

const statsColumns = `count(*) AS total, max(statusSeen) AS statusSeen, max(reviewSeen) AS reviewSeen,
  max(attemptSeen) AS attemptSeen, max(jobSeen) AS jobSeen, max(unresolvedSeen) AS unresolvedSeen`;

export function pulledCut(db: Database, read: SelectionRead): PulledCut {
  const row = db
    .query<PulledCut, [string]>(
      "SELECT captured, window_to AS windowTo FROM pulls_cut WHERE generation = ?"
    )
    .get(read.receipt.generation);
  if (!row)
    throw new HttpError(503, "pulls_unavailable", "The pull request refresh has not finished.");
  return row;
}

function coverageRows(stats: Stats, censusThrough: number): Coverage[] {
  const rows = [
    ["GitHub pull states", stats.statusSeen, "No pull state receipt is in this selection."],
    ["GitHub reviews", stats.reviewSeen, "No review receipt is in this selection."],
    [
      "GitHub workflow attempts",
      stats.attemptSeen,
      "No workflow attempt in this selection has an explicit pull request link.",
    ],
    [
      "GitHub workflow jobs",
      stats.jobSeen,
      "No job in this selection has a run attempt or check identity that links it to a pull request.",
    ],
    [
      "Unresolved receipts",
      stats.unresolvedSeen,
      "No check without a job link and no receipt without an event time is in this selection.",
    ],
  ] as const;
  return [
    {
      source: "Pull request credit",
      host: null,
      through: iso(censusThrough),
      state: "complete",
      detail:
        "This is the current credit census from the saved refresh, not the credit at the observation cutoff.",
    },
    ...rows.map(([source, through, absent]) => ({
      source,
      host: null,
      through: through === null ? null : iso(through),
      state: through === null ? ("unknown" as const) : ("partial" as const),
      detail:
        through === null
          ? absent
          : "Counts include only the receipts the store kept. The source does not certify that it has every receipt.",
    })),
  ];
}

function withCoverage(receipt: Receipt, stats: Stats, censusThrough: number): Receipt {
  return { ...receipt, coverage: [...receipt.coverage, ...coverageRows(stats, censusThrough)] };
}

/**
 * The Pulls coverage rows that `/api/pulls` adds to its receipt for every credited pull request in
 * the selection at the cutoff. Only pull requests changed after the cutoff read their versions.
 */
export function pullsCoverage(
  db: Database,
  read: SelectionRead,
  observed: number,
  cut: PulledCut
): Coverage[] {
  const historical = observed < read.observedAt;
  const prepared = `SELECT s.repo, s.number, ${evidenceNames.map((name) => `p.${name}`).join(", ")}
    FROM selected s JOIN pulls_pull p ON p.repo = s.repo AND p.number = s.number`;
  const counts = historical
    ? `moved AS MATERIALIZED (
      SELECT s.repo, s.number FROM selected s JOIN pulls_pull p ON p.repo = s.repo AND p.number = s.number
      WHERE p.changed_at > $observed
    ), ${countsSql("moved", "moved_counts")}, counts AS (
      ${prepared} WHERE p.changed_at <= $observed
      UNION ALL SELECT repo, number, ${evidenceNames.join(", ")} FROM moved_counts
    )`
    : `counts AS (${prepared})`;
  const stats = db
    .query<Stats, Bindings>(`
    WITH ${selected(read, undefined)}, ${counts}, seen AS (
      SELECT ${seenColumns(historical)}
      FROM selected s JOIN pulls_pull p ON p.repo = s.repo AND p.number = s.number
      LEFT JOIN counts c ON c.repo = s.repo AND c.number = s.number
    ) SELECT ${statsColumns} FROM seen
  `)
    .get({ ...read.bindings, ...countBindings(read.from, read.to, observed) });
  if (!stats) throw new Error("The pull request coverage query returned no row.");
  return coverageRows(stats, cut.captured);
}

export function pullRow(row: Summary): PullRow {
  const counts: PullCounts = {
    reviews: row.reviews,
    decisions: row.decisions,
    attempts: row.attempts,
    requests: row.requests,
    jobs: row.jobs,
    unresolved: row.unresolved,
  };
  return {
    repo: row.repo,
    number: row.number,
    title: row.title,
    state: row.state,
    decision: row.decision,
    updatedAt: row.updated === null ? null : iso(row.updated),
    issues: JSON.parse(row.issues) as string[],
    counts,
    failedJobs: row.failedJobs,
    changesRequested: row.changesRequested,
  };
}

const sortColumns: Record<PullSort, string> = {
  recent: "updated",
  reviews: "changesRequested",
  checks: "failedJobs",
  name: "repo || '#' || printf('%016d', number)",
};

export function list(
  db: Database,
  read: SelectionRead,
  observed: number,
  cut: PulledCut,
  filters: Filters,
  after: ListPosition | null
) {
  const historical = observed < read.observedAt;
  const counts = counted(read, observed, cut);
  const direction = filters.order === "asc" ? "ASC" : "DESC";
  const later =
    after === null
      ? "1"
      : `(sortKey IS NULL AND $key IS NOT NULL)
    OR (sortKey ${filters.order === "asc" ? ">" : "<"} $key)
    OR (sortKey IS $key AND (repo, number) > ($lastRepo, $lastNumber))`;
  const rows = db
    .query<(Summary & Stats) | (Stats & { repo: null }), Bindings>(`
    WITH ${selected(read, undefined)}, ${counts.sql}, ${summaries(historical)},
    filtered AS MATERIALIZED (
      SELECT *, ${sortColumns[filters.sort]} AS sortKey FROM summaries
      WHERE ($state IS NULL OR state = $state)
        AND ($q = '' OR instr(search, $q) > 0 OR EXISTS (
          SELECT 1 FROM scoped_credit c WHERE c.repo = summaries.repo AND c.number = summaries.number
            AND instr(lower(c.issue_key), $q) > 0))
    ), metadata AS (SELECT ${statsColumns} FROM filtered),
    page AS (SELECT * FROM filtered WHERE ${later}
      ORDER BY sortKey ${direction} NULLS LAST, repo, number LIMIT ${pageSize + 1})
    SELECT page.*, metadata.* FROM metadata LEFT JOIN page ON 1
    ORDER BY sortKey ${direction} NULLS LAST, repo, number
  `)
    .all({
      ...read.bindings,
      ...counts.bindings,
      observed,
      state: filters.state ?? null,
      q: filters.q,
      ...(after ? { key: after[0], lastRepo: after[1], lastNumber: after[2] } : {}),
    });
  const [stats] = rows;
  if (!stats) throw new Error("The pull request query returned no census row.");
  return {
    receipt: withCoverage(read.receipt, stats, cut.captured),
    total: stats.total,
    rows: rows.filter((row): row is Summary & Stats => row.repo !== null),
  };
}

export type EventRow = Omit<PullEvent, "at" | "receivedAt"> & {
  at: number | null;
  receivedAt: number;
  undated: 0 | 1;
  timeline: number;
};

export function detail(
  db: Database,
  read: SelectionRead,
  observed: number,
  cut: PulledCut,
  pull: PullKey,
  after: EventPosition | null
) {
  const historical = observed < read.observedAt;
  const counts = counted(read, observed, cut);
  const bindings = { ...read.bindings, ...counts.bindings, observed, ...pull };
  const summary = db
    .query<Summary & Stats, Bindings>(`
    WITH ${selected(read, pull)}, ${counts.sql}, ${summaries(historical)},
      metadata AS (SELECT ${statsColumns} FROM summaries)
    SELECT summaries.*, NULL AS sortKey, metadata.* FROM summaries CROSS JOIN metadata
  `)
    .get(bindings);
  if (summary === null)
    throw new HttpError(
      404,
      "pull_not_found",
      "This pull request has no credit in the selected scope."
    );
  const page =
    after === null
      ? "1"
      : "(undated > $undated OR (undated = $undated AND (timeline < $timeline OR (timeline = $timeline AND id > $id))))";
  const events = db
    .query<EventRow, Bindings>(`
    SELECT * FROM (
      SELECT id, kind, label, outcome, native AS at, received AS receivedAt, revision, url,
        run_id AS runId, attempt, native IS NULL AS undated, ${timeline} AS timeline
      FROM pulls_event e WHERE e.repo = $repo AND e.number = $number AND ${inWindow}
        AND e.visible <= $observed AND (e.until IS NULL OR e.until > $observed)
    ) WHERE ${page} ORDER BY undated, timeline DESC, id LIMIT ${pageSize + 1}
  `)
    .all({
      from: read.from,
      to: read.to,
      observed,
      ...pull,
      ...(after ? { undated: after[0], timeline: after[1], id: after[2] } : {}),
    });
  return {
    receipt: withCoverage(read.receipt, summary, cut.captured),
    pull: pullRow(summary),
    events,
  };
}

export function pullEvent({
  at,
  receivedAt,
  undated: _undated,
  timeline: _timeline,
  ...payload
}: EventRow): PullEvent {
  return { ...payload, at: at === null ? null : iso(at), receivedAt: iso(receivedAt) };
}
