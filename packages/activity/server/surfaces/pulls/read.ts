import type { Database } from "bun:sqlite";
import { type Coverage, pageSize, type Receipt } from "../../../shared/contract";
import { HttpError } from "../../http";
import { surfacePreparation } from "../../model";
import { type Bindings, iso, type SelectionRead, scopeFilter } from "../../selection";
import {
  headApproval,
  type PullEvent,
  type PullRow,
  type PullSort,
  pullCreditCoverageReason,
  type pullDetailViewSchema,
  type pullOrderSchema,
  pullsCoverageSources,
  unfinishedJobStatuses,
  unknownJobCompletionTime,
  unverifiedReviewRevision,
} from "./contract";
import {
  type CellsAt,
  type Counts,
  cellsAt,
  failed,
  findingAt,
  formAt,
  formsOf,
  type Range,
  type Receipts,
  rangeCountsSql,
  rangeReceiptsSql,
  receiptSources,
  visibleAt,
  type Window,
  windowAt,
} from "./counts";
import { reviewIdOf, reviewObservationAt } from "./review-provenance";
import {
  decisionsAtSql,
  failedQueueAction,
  legacyTerminalJob,
  pullsHistoryRevision,
  pullsJobCompletionVersion,
  pullsReviewWriteVersion,
  pullsSurface,
  statesAtSql,
  statusSeenAtSql,
} from "./schema";
import { unitUrl } from "./units";

export type Filters = {
  q: string;
  state?: PullRow["state"];
  sort: PullSort;
  order: (typeof pullOrderSchema.options)[number];
};
export type ListPosition = [number | string | null, string, number];
export type EventPosition = [0 | 1, number, string];
export type PullDetailView = (typeof pullDetailViewSchema.options)[number];
type PullKey = { repo: string; number: number };

type Prepared = PullKey &
  Receipts & {
    title: string | null;
    search: string;
    state: PullRow["state"];
    updated: number | null;
    merged_at: number | null;
    decision: PullRow["decision"];
    github_state: PullRow["state"];
    github_updated: number | null;
    github_head: string | null;
    github_merged_at: number | null;
    changed_at: number;
    status_from: number | null;
    status_seen: number | null;
    decided_from: number | null;
    decided_through: number | null;
    reviews_from: number | null;
    decisions_from: number | null;
    attempts_from: number | null;
    jobs_from: number | null;
    records_from: number | null;
    loaded: 0 | 1;
    cells: Uint8Array | null;
  };

const preparedByDatabase = new WeakMap<
  Database,
  { version: string; pulls: Map<string, Prepared> }
>();

const keyOf = (repo: string, number: number) => `${repo}#${number}`;

function preparedPulls(db: Database, read: SelectionRead) {
  const checkpoint = surfacePreparation(db, pullsSurface)?.completeFrom ?? "complete";
  const version = JSON.stringify([read.receipt.generation, checkpoint, pullsHistoryRevision(db)]);
  const prepared = preparedByDatabase.get(db);
  if (prepared?.version === version) return prepared.pulls;
  const pulls = new Map<string, Prepared>();
  for (const row of db.query<Prepared, []>("SELECT * FROM pulls_pull").all())
    pulls.set(keyOf(row.repo, row.number), row);
  preparedByDatabase.set(db, { version, pulls });
  return pulls;
}

/** A pull request of the selection at the cutoff, with its prepared row. */
export type PullAt = PullKey & {
  prepared: Prepared;
  moved: boolean;
  title: string | null;
  search: string;
  state: PullRow["state"];
  updated: number | null;
  head: string | null;
  mergedAt: number | null;
  decision: PullRow["decision"];
  seen: Seen;
};
type Seen = Receipts & { status_seen: number | null };

/**
 * The pull requests credited to an issue in the selection (with `pulls`, only those) at cutoff
 * `observed`. A pull request is `moved` when a record of it was received or superseded after the
 * cutoff. A prepared pull state can be reused after the last state receipt, and a prepared verdict
 * after the last decision became visible. Before the first one neither is known. Only the
 * intermediate cases read their receipts (`statesAtSql`, `decisionsAtSql`); with `states` or `decisions`
 * false, their title, search, state, update, head, merge time or decision is not read and stays
 * null. The census's merged or closed record has no receipt time, so only the generation's own
 * cutoff shows it.
 */
export function pullsAt(
  db: Database,
  read: SelectionRead,
  observed: number,
  options: {
    pulls?: readonly PullKey[];
    exactCensusKeys?: readonly PullKey[];
    merged?: boolean;
    states?: boolean;
    decisions?: boolean;
    reviewWritesUnknown?: boolean;
  } = {}
): PullAt[] {
  const { merged = false, reviewWritesUnknown = false } = options;
  const pulls = preparedPulls(db, read);
  const credited = options.exactCensusKeys
    ? db
        .query<PullKey, [string]>(`SELECT value ->> 0 AS repo, value ->> 1 AS number
          FROM json_each(?) k WHERE EXISTS (
            SELECT 1 FROM pulls_credit c INDEXED BY pulls_credit_pull
            WHERE c.repo = k.value ->> 0 AND c.number = k.value ->> 1
          )`)
        .all(JSON.stringify(options.exactCensusKeys.map(({ repo, number }) => [repo, number])))
    : db
        .query<PullKey, Bindings>(
          `SELECT DISTINCT repo, number FROM pulls_credit
          WHERE ${scopeFilter(read.receipt.scope, { issue: "issue_key", project: "project" }, db).sql}${options.pulls ? " AND (repo, number) IN (SELECT value ->> 0, value ->> 1 FROM json_each($pulls))" : ""}`
        )
        .all({
          ...read.bindings,
          ...(options.pulls
            ? { pulls: JSON.stringify(options.pulls.map(({ repo, number }) => [repo, number])) }
            : {}),
        });
  const census = observed >= read.observedAt;
  const rows = credited.flatMap(({ repo, number }) => pulls.get(keyOf(repo, number)) ?? []);
  const after = (time: number | null) => time !== null && time > observed;
  const atOrBefore = (time: number | null) => time !== null && time <= observed;
  const findStates = rows.filter((row) => after(row.status_seen) && atOrBefore(row.status_from));
  const findDecisions = rows.filter(
    (row) => after(row.decided_through ?? row.reviews_seen) && atOrBefore(row.decided_from)
  );
  type StateAt = PullKey & {
    title: string | null;
    search: string;
    state: PullRow["state"];
    updated: number | null;
    head: string | null;
    merged: number | null;
  };
  const lookup = <T extends PullKey>(sql: string, found: Prepared[]) =>
    new Map(
      (found.length === 0
        ? []
        : db
            .query<T, Bindings>(sql)
            .all({ pulls: JSON.stringify(found.map((row) => [row.repo, row.number])), observed })
      ).map((row) => [keyOf(row.repo, row.number), row])
    );
  const states = lookup<StateAt>(statesAtSql(merged), options.states === false ? [] : findStates);
  const seen = lookup<PullKey & { seen: number | null }>(statusSeenAtSql, findStates);
  const decisions = lookup<PullKey & { decision: PullRow["decision"] }>(
    decisionsAtSql,
    options.decisions === false || reviewWritesUnknown ? [] : findDecisions
  );
  return rows.map((row) => {
    const key = keyOf(row.repo, row.number);
    const restated = after(row.status_seen);
    const state = restated ? states.get(key) : undefined;
    return {
      repo: row.repo,
      number: row.number,
      prepared: row,
      moved: row.changed_at > observed,
      title: restated ? (state?.title ?? null) : row.title,
      search: restated ? (state?.search ?? keyOf(row.repo, row.number).toLowerCase()) : row.search,
      state: census ? row.state : restated ? (state?.state ?? "unknown") : row.github_state,
      updated: census ? row.updated : restated ? (state?.updated ?? null) : row.github_updated,
      head: restated ? (state?.head ?? null) : row.github_head,
      mergedAt: census ? row.merged_at : restated ? (state?.merged ?? null) : row.github_merged_at,
      decision: reviewWritesUnknown
        ? atOrBefore(row.decided_from)
          ? "unknown"
          : null
        : after(row.decided_through ?? row.reviews_seen)
          ? (decisions.get(key)?.decision ?? null)
          : row.decision,
      seen: {
        reviews_seen: row.reviews_seen,
        attempts_seen: row.attempts_seen,
        jobs_seen: row.jobs_seen,
        unresolved_seen: row.unresolved_seen,
        status_seen: restated ? (seen.get(key)?.seen ?? null) : row.status_seen,
      },
    };
  });
}

/** A pull request's row of the list at the cutoff, before its issue keys. */
export type Summary = PullKey & {
  title: string | null;
  search: string;
  state: PullRow["state"];
  updated: number | null;
  decision: PullRow["decision"];
  counts: PullRow["counts"];
  failedJobs: number | null;
  changesRequested: number | null;
  record: PullRow["record"];
  seen: Seen;
};

function summaries(
  db: Database,
  read: SelectionRead,
  observed: number,
  pulls: PullAt[],
  cut: PulledCut
) {
  if (pulls.length === 0) return [];
  const window = windowAt(read.from, read.to, observed);
  const reviewWritesUnknown = reviewWritesUnknownAt(cut, observed);
  const legacyJobs = cut.jobCompletionKnown ? undefined : legacyJobsAt(db, pulls, window);
  const parts = pulls.map((row) =>
    cellsAt(row.repo, row.number, row.prepared.cells, row.moved, window)
  );
  const exact = exactReads(db, window, parts);
  return pulls.map((row, index): Summary => {
    const key = keyOf(row.repo, row.number);
    const part = parts[index] as CellsAt;
    const counts = { ...part.counts };
    const exactCounts = exact.counts.get(key);
    if (exactCounts)
      for (const name of Object.keys(counts) as (keyof Counts)[]) counts[name] += exactCounts[name];
    const has = (from: number | null) => from !== null && from <= observed;
    const known = (condition: boolean, value: number) => (condition ? value : null);
    const { reviews_from, decisions_from, attempts_from, jobs_from, records_from } = row.prepared;
    const { loaded, status_from } = row.prepared;
    const reviewed = !reviewWritesUnknown && (has(reviews_from) || has(decisions_from));
    const attempted = has(attempts_from) && counts.attempts_unknown === 0;
    const legacy = legacyJobs?.get(key);
    const jobbed = has(jobs_from) && counts.jobs_unknown === 0 && !legacy?.possibleCompletions;
    const seen = row.moved ? movedSeen(row.seen, part.receipts, exact.receipts.get(key)) : row.seen;
    const unresolved = counts.unresolved + (legacy?.inReceiptWindow ?? 0);
    const unresolvedKnown =
      has(records_from) && (!reviewWritesUnknown || seen.reviews_seen === null || unresolved === 0);
    const lastLegacyReceipt = legacy?.lastReceipt ?? null;
    return {
      repo: row.repo,
      number: row.number,
      title: row.title,
      search: row.search,
      state: row.state,
      updated: row.updated,
      decision: row.decision,
      counts: {
        reviews: known(!reviewWritesUnknown && has(reviews_from), counts.reviews),
        decisions: known(reviewed, counts.decisions),
        attempts: known(attempted, counts.attempts),
        requests: known(attempted, counts.requests),
        jobs: known(jobbed, counts.jobs - (legacy?.inSavedWindow ?? 0)),
        unresolved: known(unresolvedKnown, unresolved),
      },
      failedJobs: known(jobbed, counts.failed_jobs - (legacy?.failuresInSavedWindow ?? 0)),
      changesRequested: known(reviewed, counts.changes_requested),
      record:
        loaded === 0 ? "not_loaded" : has(status_from) || has(records_from) ? "loaded" : "none",
      seen:
        lastLegacyReceipt !== null &&
        (seen.unresolved_seen === null || lastLegacyReceipt > seen.unresolved_seen)
          ? { ...seen, unresolved_seen: lastLegacyReceipt }
          : seen,
    };
  });
}

function legacyJobsAt(db: Database, pulls: readonly PullKey[], window: Window) {
  type LegacyJobs = PullKey & {
    inSavedWindow: number;
    failuresInSavedWindow: number;
    possibleCompletions: number;
    inReceiptWindow: number;
    lastReceipt: number;
  };
  const savedWindow = "e.timeline >= $from AND e.timeline < $to";
  const receiptWindow = "e.received >= $from AND e.received < $to";
  const rows = db
    .query<LegacyJobs, Bindings>(`SELECT e.repo, e.number,
      count(*) FILTER (WHERE ${savedWindow}) AS inSavedWindow,
      count(*) FILTER (WHERE ${savedWindow} AND e.outcome IN (${failed})) AS failuresInSavedWindow,
      count(*) FILTER (WHERE e.timeline < $to AND e.received >= $from) AS possibleCompletions,
      count(*) FILTER (WHERE ${receiptWindow}) AS inReceiptWindow,
      max(e.received) AS lastReceipt
      FROM json_each($pulls) p CROSS JOIN pulls_event e
        ON e.repo = p.value ->> 0 AND e.number = p.value ->> 1 AND e.undated = 0
      WHERE ${legacyTerminalJob("e")} AND ${visibleAt(formsOf("e").own)}
      GROUP BY e.repo, e.number`)
    .all({
      pulls: JSON.stringify(pulls.map(({ repo, number }) => [repo, number])),
      from: window.from,
      to: window.to,
      observed: window.observed,
    });
  return new Map(rows.map((row) => [keyOf(row.repo, row.number), row]));
}

function movedSeen(prepared: Seen, cells: Receipts, exact: Receipts | undefined): Seen {
  const seen: Seen = { ...prepared };
  for (const [name] of receiptSources) {
    const values = [cells[name], exact?.[name] ?? null].filter((value) => value !== null);
    seen[name] = values.length === 0 ? null : Math.max(...values);
  }
  return seen;
}

function exactReads(
  db: Database,
  window: Window,
  parts: { countRanges: Range[]; receiptRanges: Range[] }[]
) {
  const countRanges = parts.flatMap((part) => part.countRanges);
  const receiptRanges = parts.flatMap((part) => part.receiptRanges);
  const keyed = <T extends PullKey>(rows: T[]) =>
    new Map(rows.map((row) => [keyOf(row.repo, row.number), row]));
  return {
    counts: keyed(
      countRanges.length === 0
        ? []
        : db
            .query<PullKey & Counts, Bindings>(rangeCountsSql)
            .all({ ranges: JSON.stringify(countRanges), observed: window.observed })
    ),
    receipts: keyed(
      receiptRanges.length === 0
        ? []
        : db.query<PullKey & Receipts, Bindings>(rangeReceiptsSql).all({
            ranges: JSON.stringify(receiptRanges),
            observed: window.observed,
            cutStart: window.cutStart,
          })
    ),
  };
}

/** The generation's prepared cut: when the refresh read the credit census. */
export type PulledCut = {
  captured: number;
  observedAt: number;
  reviewWritesKnown: boolean;
  jobCompletionKnown: boolean;
};

/**
 * The cut of the Pulls surface's last good preparation, which can be older than the receipt's
 * generation when a later Pulls refresh failed: the Pulls tables keep that preparation.
 */
export function pulledCut(db: Database) {
  const preparation = surfacePreparation(db, pullsSurface);
  const row =
    preparation?.generation == null
      ? null
      : db
          .query<
            {
              captured: number;
              from: number | null;
              to: number | null;
              eligibilityVersion: number | null;
            },
            [number | null, string]
          >(
            `SELECT captured, window_from AS "from", window_to AS "to",
              eligibility_version AS eligibilityVersion
             FROM pulls_cut LEFT JOIN pulls_newest_cut ON observed_at = ?
             WHERE generation = ?`
          )
          .get(preparation.observedAt, preparation.generation);
  if (!row || preparation?.observedAt == null)
    throw new HttpError(503, "pulls_unavailable", "The pull request refresh has not finished.");
  const window = row.from !== null && row.to !== null ? { from: row.from, to: row.to } : null;
  return {
    captured: row.captured,
    observedAt: preparation.observedAt,
    reviewWritesKnown: (row.eligibilityVersion ?? 0) >= pullsReviewWriteVersion,
    jobCompletionKnown: (row.eligibilityVersion ?? 0) >= pullsJobCompletionVersion,
    preparation,
    window,
  };
}

export const reviewWritesUnknownAt = (cut: PulledCut, observed: number) =>
  !cut.reviewWritesKnown && observed < cut.observedAt;

const partial =
  "Counts include only the receipts the store kept. The source does not certify that it has every receipt.";
const newestOnly =
  "Earlier workflow status can be missing when the store replaces it. A check observation can prove a verdict while the job's completion time is unknown. A pull_request attempt that names no pull request counts only if one pull request recorded the attempt's commit as its head at creation. Other unlinked attempts and their jobs are absent from the counts.";

const sourceRows: [keyof typeof pullsCoverageSources, keyof Seen, string, string][] = [
  ["states", "status_seen", "No pull state receipt is in this selection.", partial],
  ["reviews", "reviews_seen", "No review receipt is in this selection.", partial],
  [
    "attempts",
    "attempts_seen",
    "No workflow attempt in this selection has an explicit pull request link.",
    `${partial} ${newestOnly}`,
  ],
  [
    "jobs",
    "jobs_seen",
    "No job in this selection has a run attempt or check identity that links it to a pull request.",
    `${partial} ${newestOnly}`,
  ],
  [
    "unresolved",
    "unresolved_seen",
    "This selection has none of the check observations or other receipts with unknown event time.",
    partial,
  ],
];

const census =
  "This is the current credit census from the saved refresh, not the credit at the observation cutoff.";

function coverageRows(
  rows: readonly { seen: Seen }[],
  credited: readonly PullAt[],
  captured: number,
  behind: { count: number; since: string } | null,
  reviewWritesUnknown = false
): Coverage[] {
  const unloaded = credited.filter(({ prepared }) => prepared.loaded === 0).length;
  const gaps = [
    unloaded === 0
      ? null
      : `Not loaded yet: ${unloaded} of ${credited.length} credited pull requests. Their counts are unknown until a refresh reads them.`,
    behind === null
      ? null
      : `Changed since their rows were read: ${behind.count} of ${credited.length} credited pull requests, the earliest at ${behind.since}. Their rows are those of the last read.`,
  ].filter((text) => text !== null);
  return [
    {
      source: pullsCoverageSources.credit,
      host: null,
      through: credited.length === 0 ? null : iso(captured),
      state: credited.length === 0 ? "unknown" : "partial",
      detail: [census, pullCreditCoverageReason, ...gaps].join(" "),
    },
    ...sourceRows.map(([source, column, absent, kept]): Coverage => {
      if (
        reviewWritesUnknown &&
        (source === "reviews" ||
          (source === "unresolved" &&
            rows.some(({ seen }) => seen.reviews_seen !== null && seen.unresolved_seen !== null)))
      ) {
        return {
          source: pullsCoverageSources[source],
          host: null,
          through: null,
          state: "unknown",
          detail: "The saved refresh does not have review write times for this historical cutoff.",
        };
      }
      let through: number | null = null;
      for (const { seen } of rows) {
        const value = seen[column];
        if (value !== null && (through === null || value > through)) through = value;
      }
      return {
        source: pullsCoverageSources[source],
        host: null,
        through: through === null ? null : iso(through),
        state: through === null ? "unknown" : "partial",
        detail: through === null ? absent : kept,
      };
    }),
  ];
}

function withCoverage(
  receipt: Receipt,
  rows: readonly Summary[],
  credited: readonly PullAt[],
  captured: number,
  behind: { count: number; since: string } | null,
  reviewWritesUnknown: boolean
): Receipt {
  return {
    ...receipt,
    coverage: [
      ...receipt.coverage,
      ...coverageRows(rows, credited, captured, behind, reviewWritesUnknown),
    ],
  };
}

/**
 * The Pulls coverage rows for every credited pull request in the selection at cutoff `observed`,
 * as `/api/pulls` adds them to its receipt with no filter. A pull request that is not `moved` had
 * every record by the cutoff, so its prepared receipts are its receipts there. Only the others
 * read their receipts at the cutoff.
 */
export function pullsCoverage(
  db: Database,
  read: SelectionRead,
  observed: number,
  cut: PulledCut,
  pulls = pullsAt(db, read, observed)
): Coverage[] {
  const exact = (pull: PullAt) => pull.moved || !cut.jobCompletionKnown;
  const seen = [
    ...pulls.filter((pull) => !exact(pull)),
    ...summaries(db, read, observed, pulls.filter(exact), cut),
  ];
  return coverageRows(
    seen,
    pulls,
    cut.captured,
    behindIn(db, read).summary,
    reviewWritesUnknownAt(cut, observed)
  );
}

/** The credited issue keys in the selection of each pull request, as JSON arrays. */
export function issuesOf(db: Database, read: SelectionRead, pulls: readonly PullKey[]) {
  const { sql } = scopeFilter(
    read.receipt.scope,
    { issue: "c.issue_key", project: "c.project" },
    db
  );
  const query = db.query<{ issues: string }, Bindings>(`SELECT
    (SELECT json_group_array(c.issue_key ORDER BY c.issue_key)
      FROM pulls_credit c INDEXED BY pulls_credit_pull
      WHERE c.repo = $repo AND c.number = $number AND ${sql}) AS issues`);
  return pulls.map(
    ({ repo, number }) => query.get({ ...read.bindings, repo, number })?.issues ?? "[]"
  );
}

/**
 * The credited pull requests of the selection whose kept rows are behind (`pulls_behind`): the
 * refresh found them changed after their rows were prepared and could not read them again yet.
 * `keys` holds each one's `keyOf`, and `summary` their number with the earliest change among them,
 * null when there are none. The cutoff does not select them: the rows of any cutoff are the kept
 * ones.
 */
export function behindIn(db: Database, read: SelectionRead) {
  const { sql } = scopeFilter(
    read.receipt.scope,
    { issue: "c.issue_key", project: "c.project" },
    db
  );
  const rows = db
    .query<PullKey & { changed_at: number }, Bindings>(
      `SELECT b.repo, b.number, b.changed_at FROM pulls_behind b
      WHERE EXISTS (SELECT 1 FROM pulls_credit c INDEXED BY pulls_credit_pull
        WHERE c.repo = b.repo AND c.number = b.number AND ${sql})`
    )
    .all(read.bindings);
  const since = rows.reduce(
    (earliest, row) => (earliest === null ? row.changed_at : Math.min(earliest, row.changed_at)),
    null as number | null
  );
  return {
    keys: new Set(rows.map(({ repo, number }) => keyOf(repo, number))),
    summary: since === null ? null : { count: rows.length, since: iso(since) },
  };
}

export function pullRow(row: Summary & { issues: string; behind: boolean }): PullRow {
  return {
    repo: row.repo,
    number: row.number,
    title: row.title,
    state: row.state,
    decision: row.decision,
    ...headApproval(row.decision),
    updatedAt: row.updated === null ? null : iso(row.updated),
    issues: JSON.parse(row.issues) as string[],
    counts: row.counts,
    failedJobs: row.failedJobs,
    changesRequested: row.changesRequested,
    record: row.record,
    behind: row.behind,
  };
}

const sortKeys: Record<PullSort, (row: Summary) => ListPosition[0]> = {
  recent: (row) => row.updated,
  reviews: (row) => row.changesRequested,
  checks: (row) => row.failedJobs,
  name: (row) => `${row.repo}#${String(row.number).padStart(16, "0")}`,
};

function compare(order: Filters["order"], a: ListPosition, b: ListPosition) {
  const [aKey, aRepo, aNumber] = a;
  const [bKey, bRepo, bNumber] = b;
  if (aKey !== bKey) {
    if (aKey === null) return 1;
    if (bKey === null) return -1;
    return (aKey < bKey ? -1 : 1) * (order === "asc" ? 1 : -1);
  }
  if (aRepo !== bRepo) return aRepo < bRepo ? -1 : 1;
  return aNumber - bNumber;
}

export function list(
  db: Database,
  read: SelectionRead,
  observed: number,
  cut: PulledCut,
  filters: Filters,
  after: ListPosition | null
) {
  const needsStates = filters.state !== undefined || filters.q !== "" || filters.sort === "recent";
  const reviewWritesUnknown = reviewWritesUnknownAt(cut, observed);
  const atCutoff = pullsAt(db, read, observed, {
    states: needsStates,
    decisions: false,
    reviewWritesUnknown,
  });
  const { sql: scoped } = scopeFilter(
    read.receipt.scope,
    { issue: "c.issue_key", project: "c.project" },
    db
  );
  const issueMatches =
    filters.q === ""
      ? new Set<string>()
      : new Set(
          db
            .query<PullKey, Bindings>(
              `SELECT DISTINCT c.repo, c.number FROM pulls_credit c
              WHERE ${scoped} AND instr(lower(c.issue_key), $q) > 0`
            )
            .all({ ...read.bindings, q: filters.q })
            .map(({ repo, number }) => keyOf(repo, number))
        );
  const shown = atCutoff.filter(
    (row) =>
      (filters.state === undefined || row.state === filters.state) &&
      (filters.q === "" ||
        row.search.includes(filters.q) ||
        issueMatches.has(keyOf(row.repo, row.number)))
  );
  const rows = summaries(db, read, observed, shown, cut);
  const key = sortKeys[filters.sort];
  const page = rows
    .map((row) => ({ row, position: [key(row), row.repo, row.number] as ListPosition }))
    .filter(({ position }) => after === null || compare(filters.order, position, after) > 0)
    .sort((a, b) => compare(filters.order, a.position, b.position))
    .slice(0, pageSize + 1);
  const pageRows = page.map(({ row }) => row);
  const shownAt = new Map(
    pullsAt(db, read, observed, { pulls: pageRows, reviewWritesUnknown }).map((row) => [
      keyOf(row.repo, row.number),
      row,
    ])
  );
  const issues = issuesOf(db, read, pageRows);
  const behind = behindIn(db, read);
  return {
    receipt: withCoverage(
      read.receipt,
      rows,
      atCutoff,
      cut.captured,
      behind.summary,
      reviewWritesUnknown
    ),
    total: rows.length,
    behind: behind.summary,
    rows: page.map(({ row, position }, index) => {
      const shownRow = shownAt.get(keyOf(row.repo, row.number));
      return {
        ...row,
        title: shownRow?.title ?? null,
        state: shownRow?.state ?? row.state,
        updated: shownRow?.updated ?? null,
        decision: shownRow?.decision ?? null,
        sortKey: position[0],
        issues: issues[index] ?? "[]",
        behind: behind.keys.has(keyOf(row.repo, row.number)),
      };
    }),
  };
}

export type EventRow = Omit<
  PullEvent,
  "at" | "receivedAt" | "startedAt" | "availableAt" | "url" | "finding"
> & {
  repo: string;
  number: number;
  at: number | null;
  receivedAt: number;
  startedAt: number | null;
  availableAt: number | null;
  undated: 0 | 1;
  timeline: number;
  finding: 0 | 1;
};

function eventsSql(
  undated: 0 | 1,
  view: PullDetailView,
  moved: boolean,
  reviewWritesUnknown: boolean,
  jobCompletionKnown: boolean
) {
  const page = (time: string, id: string) => `${time} >= $from AND ${time} < $before
    AND ($id IS NULL OR ${time} < $last OR (${time} = $last AND ${id} > $id))`;
  const { own, atStart, atNativeTime } = formsOf("e");
  const legacy = `(${legacyTerminalJob("e")} AND ${visibleAt(own)})`;
  const dateClass = jobCompletionKnown
    ? "e.undated"
    : `CASE WHEN ${legacy} THEN 1 ELSE e.undated END`;
  const timeline = jobCompletionKnown
    ? own.time
    : `CASE WHEN ${legacy} THEN e.received ELSE ${own.time} END`;
  const shown =
    view === "findings"
      ? findingAt("e")
      : `(${visibleAt(own)} OR (${visibleAt(atNativeTime)}
        AND NOT (${atStart.time} >= $from AND ${atStart.time} < $to)))`;
  const keyed = `SELECT e.repo, e.number, e.id AS id, ${formAt("e", "kind")}, e.label,
      CASE WHEN ${dateClass} = 0 THEN ${own.time} END AS at, e.revision, e.run_id AS runId, e.attempt,
      ${dateClass} AS undated, ${timeline} AS timeline, ${findingAt("e")} AS finding,
      CASE WHEN ${visibleAt(own)} THEN e.started_at END AS startedAt,
      CASE WHEN ${visibleAt(own)} THEN e.available_at END AS availableAt
    FROM pulls_event e
    WHERE e.repo = $repo AND e.number = $number AND ${dateClass} = ${undated}
      ${reviewWritesUnknown ? "AND e.kind NOT IN ('review', 'decision')" : ""}
      AND ${page(timeline, "e.id")} AND ${shown}`;
  const started = `SELECT e.repo, e.number, e.id, e.kind || '_unknown', NULL, e.received, e.label,
      ${atStart.time}, e.revision, e.run_id, e.attempt, 0, ${atStart.time}, 0, NULL, NULL
    FROM pulls_event e
    WHERE e.repo = $repo AND e.number = $number
      AND ${page(atStart.time, "e.id")} AND ${visibleAt(atStart)}`;
  const actions = `SELECT q.repo, q.number, q.id, 'queue', q.action, q.received, q.reason, NULL,
      NULL, NULL, NULL, 1, q.received, ${failedQueueAction("q")}, NULL, NULL
    FROM pulls_queue q
    WHERE q.repo = $repo AND q.number = $number AND q.received <= $observed
      AND ${page("q.received", "q.id")}
      ${view === "findings" ? `AND ${failedQueueAction("q")}` : ""}`;
  const arms = [keyed];
  if (undated === 0 && view === "all" && moved) arms.push(started);
  if (undated === 1) arms.push(actions);
  return `${arms.join(" UNION ALL ")} ORDER BY timeline DESC, id LIMIT $limit`;
}

export function detail(
  db: Database,
  read: SelectionRead,
  observed: number,
  cut: PulledCut,
  pull: PullKey,
  view: PullDetailView,
  after: EventPosition | null
) {
  const reviewWritesUnknown = reviewWritesUnknownAt(cut, observed);
  const pulls = pullsAt(db, read, observed, { pulls: [pull], reviewWritesUnknown });
  const [summary] = summaries(db, read, observed, pulls, cut);
  if (summary === undefined)
    throw new HttpError(
      404,
      "pull_not_found",
      `No saved credit matches this pull request in the selected scope. ${pullCreditCoverageReason}`
    );
  const [issues] = issuesOf(db, read, [pull]);
  const events: EventRow[] = [];
  for (const undated of [0, 1] as const) {
    if (after !== null && after[0] > undated) continue;
    const resume = after !== null && after[0] === undated;
    events.push(
      ...db
        .query<EventRow, Bindings>(
          eventsSql(
            undated,
            view,
            pulls[0]?.moved === true,
            reviewWritesUnknown,
            cut.jobCompletionKnown
          )
        )
        .all({
          ...pull,
          observed,
          from: read.from,
          to: read.to,
          before: resume ? Math.min(read.to, after[1] + 1) : read.to,
          last: resume ? after[1] : null,
          id: resume ? after[2] : null,
          limit: pageSize + 1 - events.length,
        })
    );
    if (events.length > pageSize) break;
  }
  const behind = behindIn(db, read);
  return {
    receipt: withCoverage(
      read.receipt,
      [summary],
      pulls,
      cut.captured,
      behind.summary,
      reviewWritesUnknown
    ),
    behind: behind.summary,
    pull: pullRow({
      ...summary,
      issues: issues ?? "[]",
      behind: behind.keys.has(keyOf(pull.repo, pull.number)),
    }),
    events,
  };
}

export function pullEvent(
  db: Database,
  observed: number,
  {
    at,
    receivedAt,
    startedAt,
    availableAt,
    revision,
    undated: _undated,
    timeline: _timeline,
    repo,
    number,
    finding,
    ...payload
  }: EventRow
): PullEvent {
  const review = payload.kind === "review" || payload.kind === "decision";
  const reviewId = reviewIdOf(payload);
  const rest =
    reviewId === undefined ? null : reviewObservationAt(db, { repo, number, reviewId }, observed);
  const completionUnknown =
    payload.kind === "job" &&
    payload.outcome !== null &&
    !(unfinishedJobStatuses as readonly string[]).includes(payload.outcome) &&
    at === null;
  return {
    ...payload,
    at: at === null ? null : iso(at),
    receivedAt: iso(receivedAt),
    revision: review ? null : revision,
    ...(review && payload.outcome !== "dismissed" && { revisionReason: unverifiedReviewRevision }),
    ...(reviewId !== undefined && {
      reviewProvenance: {
        githubRest: rest && { ...rest, observedAt: iso(rest.observedAt) },
        webhookHead: null,
        reviewedCommitMatchesWebhookHead: null,
      },
    }),
    ...(completionUnknown && { timeReason: unknownJobCompletionTime }),
    ...(startedAt === null ? {} : { startedAt: iso(startedAt) }),
    ...(availableAt === null ? {} : { availableAt: iso(availableAt) }),
    url: unitUrl({ repo, number, ...payload }),
    finding: finding === 1,
  };
}
