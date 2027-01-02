import type { Database } from "bun:sqlite";
import type { Coverage } from "../../../shared/contract";
import { issueCoverageGap } from "../../../shared/issue-coverage";
import {
  sessionMembershipGapReason,
  unverifiedSessionMembershipReason,
} from "../../../shared/session-membership";
import { type SurfacePreparation, spansDescribe, surfacePreparation } from "../../model";
import {
  type Bindings,
  markSurfaceAge,
  readHostCoverage,
  type SelectionRead,
} from "../../selection";
import { pullCreditCoverageReason, pullsCoverageSources } from "../pulls/contract";
import { deploysSurface, type Production } from "./deploys";
import { type Claims, laggingHost } from "./figures";

/**
 * The state of one source of the Overview for one request. `observed` is its receipt cutoff, and
 * `completeFrom`, while a first fill still loads earlier days, the UTC day from which its data is
 * complete.
 */
export type SourceState =
  | { state: "current"; observed: number; completeFrom: number | null }
  | { state: "behind"; observed: number; reason: string; completeFrom: number | null }
  | { state: "missing"; reason: string };

/** The states the Overview's figures depend on, read once in a route's `withSelection`. */
export interface OverviewSources {
  /** S2: the session periods of this generation. */
  sessions: SourceState;
  sessionCount?: { recorded: number; membershipComplete: boolean };
  /** S3 and S4: the check-in and work tables, one preparation. */
  overview: SourceState;
  /** S5: the Pulls surface. */
  pulls: SourceState;
  pullsRead?: {
    coverage: readonly Coverage[];
    counts: { open: number; merged: number };
    mergeCreditGap?: string | null;
  };
  /** S10: the production tables, which say which running builds hold each merge. */
  deploys?: SourceState;
  /** S9: the Timeline's prepared session hours, set once a read of them has answered. */
  hours?: SourceState;
  /** S7: the host receipts the route reads, read only while the session periods are current. */
  hosts: readonly Coverage[];
  issueTree?: Coverage;
  membershipReason?: string;
  /** S8: the latest refresh's failure. */
  refreshError: string | null;
  /** Why the selection's issue counts are not proved complete: unset only when a complete
   * issue-snapshot receipt proves them, so an absent receipt is a gap too. */
  issueGap?: string;
  /** Why the walk over the parents places some issues under no top-level issue, for a project
   * or all projects, whose receipt leaves it out (`SelectionRead.walkGap`). The agent hours of
   * each row's tree read the walk, so they cannot be proved complete without it. */
  walkGap?: string;
  /** S5: the pull requests linked to the selection whose state at the cutoff is unknown, once the
   * Pulls reader has answered. They are in no list, so the lists can miss some. */
  pullsUnknown?: number;
  /** S5: the pull requests of the selection that changed after their rows were read, once the
   * Pulls reader has answered. Their rows are those of the last read. */
  pullsBehind?: { count: number; since: string } | null;
  /** S4: the issues of the selection that have a record at the cut whose priority that record
   * does not carry, once the should-move reader has answered. They can belong on that card and
   * are not on it. An issue with no record at the cut is unknown to every open-work figure, which
   * the counts already state, so it is not one of these. */
  priorityUnknown?: number;
  /** S4: the issues of the selection whose resolved priority is critical or high and that nobody
   * claims, but whose status the current issue tree withholds, once the should-move reader has
   * answered. The card leaves them out whatever that status is, so it can miss some of them. */
  statusWithheld?: number;
  /** S4: the oldest issue event the should-move read holds for the selection, set only when the
   * card's checkpoint reaches back before it. Then the card cannot tell an issue untouched since
   * the checkpoint from one the records hold no event that far back for, so it refuses. */
  shouldMoveBeforeFirst?: number;
  /** S10: the merges of the check-in the production step cannot place, once it has answered,
   * with how many merges each reason covers. Such a merge is never waiting for a deploy. */
  productionNotKnown?: { merges: number; reasons: { reason: string; merges: number }[] };
  /** S10: why current production is unknown for the selection. */
  productionUnknown?: string;
  /** S10: how many of the check-in's merges the production step answered for (live, partly
   * live, waiting for a deploy or not known), once it has answered. */
  productionRecorded?: number;
}

/** What a claim needs from the request besides its sources. */
export interface ClaimContext {
  experiments: boolean;
  /** The window start. */
  from: number;
  /** The event cutoff. */
  to: number;
  checkpoint?: number;
  /** The start of the comments and documents the check-in keeps. */
  retainedFrom?: number | null;
}

/** The claim context of a request outside the check-in. */
export function claimContext(read: SelectionRead): ClaimContext {
  return { experiments: read.receipt.scope.kind === "experiments", from: read.from, to: read.to };
}
/** The latest snapshot of the issue `key` at the event time `at`, received by `$observedAt`. */
export function snapshotAt(key: string, at = "$to") {
  return `(SELECT s.rowid FROM overview_work_snapshot s
    WHERE s.issue_key = ${key} AND s.at <= ${at} AND s.observed_at <= $observedAt
    ORDER BY s.at DESC, s.event_id DESC, s.observed_at DESC LIMIT 1)`;
}

/**
 * The scoped issues at the cut, each with its snapshot and its state: open, done, closedOther,
 * unknown (no snapshot at the cut), or notCreated (a creation record after the cut, received by
 * `$observedAt`: Dispatch's `issue.created`, or the creation snapshot of either source, which for an
 * issue life is its filing). It defines `work` as those issues without the notCreated ones, which
 * every Overview count, page, chain and series reads. When the Overview's tables cannot be read,
 * every scoped issue is unknown. A title or status the current issue tree withholds is not taken
 * from the snapshot, and an issue whose status it withholds is unknown (`status_hidden`).
 */
export function issuesAtCut(read: SelectionRead, readable: boolean) {
  const atCut = readable
    ? `SELECT c.issue_key, i.at, i.event_id, i.observed_at,
        CASE WHEN c.title_hidden THEN NULL ELSE i.title END AS title,
        CASE WHEN c.status_hidden THEN NULL ELSE i.status END AS status, i.owner,
        CASE WHEN i.rowid IS NOT NULL THEN iif(c.status_hidden, 'unknown', i.state)
          WHEN EXISTS (SELECT 1 FROM checkin_dispatch d WHERE d.issue_key = c.issue_key
            AND d.kind = 'issue.created' AND d.at > $to AND d.observed <= $observedAt) THEN 'notCreated'
          WHEN EXISTS (SELECT 1 FROM overview_work_snapshot f WHERE f.issue_key = c.issue_key
            AND f.created = 1 AND f.at > $to AND f.observed_at <= $observedAt) THEN 'notCreated'
          ELSE 'unknown' END AS state, c.status_hidden
      FROM scoped c LEFT JOIN overview_work_snapshot i ON i.rowid = ${snapshotAt("c.issue_key")}`
    : `SELECT issue_key, NULL AS at, NULL AS event_id, NULL AS observed_at, title, status,
        NULL AS owner, 'unknown' AS state, status_hidden FROM scoped`;
  return `WITH ${read.scoped}, issues_at_cut AS MATERIALIZED (${atCut}),
    work AS (SELECT * FROM issues_at_cut WHERE state <> 'notCreated')`;
}

const notPrepared = "the last refresh did not prepare it";

function preparationState(
  preparation: SurfacePreparation | null,
  read: SelectionRead,
  observedAt: number
): SourceState {
  if (preparation?.generation == null || preparation.observedAt === null)
    return { state: "missing", reason: preparation?.reason ?? notPrepared };
  const observed = Math.min(observedAt, preparation.observedAt);
  const { completeFrom } = preparation;
  if (preparation.generation !== read.receipt.generation)
    return { state: "behind", observed, reason: preparation.reason ?? notPrepared, completeFrom };
  return { state: "current", observed, completeFrom };
}

type PopulationRead = () => { sql: string; bindings: Bindings };

/**
 * Reads the state of each source inside the route's `withSelection`. For routes that count
 * sessions, `members` supplies the selected session population. `hosts` can supply a different
 * population for host receipts. Both require session spans for the selected generation.
 */
export function readOverviewSources(
  db: Database,
  read: SelectionRead,
  {
    observedAt,
    hosts,
    members,
  }: { observedAt: number; hosts?: PopulationRead; members?: PopulationRead }
): OverviewSources {
  const preparation = surfacePreparation(db, "overview");
  markSurfaceAge(read.receipt, preparation, read.from);
  const issueTree = read.receipt.coverage.find(({ source }) => source === "issue tree");
  const sessions: SourceState = spansDescribe(db, read.receipt.generation)
    ? { state: "current", observed: observedAt, completeFrom: null }
    : { state: "missing", reason: "the read model has no session periods for the data it shows" };
  const population = sessions.state === "current" ? members?.() : undefined;
  const hostPopulation = sessions.state === "current" ? (hosts?.() ?? population) : undefined;
  const sessionCount = population && {
    recorded:
      db
        .query<{ count: number }, Bindings>(
          `SELECT count(*) AS count FROM (SELECT DISTINCT host, session_id FROM (${population.sql}))`
        )
        .get(population.bindings)?.count ?? 0,
    membershipComplete: sessionMembershipGapReason(read.receipt) === undefined,
  };
  const issueGap = issueCoverageGap(read.receipt);
  return {
    sessions,
    overview: preparationState(preparation, read, observedAt),
    pulls: preparationState(surfacePreparation(db, "pulls"), read, observedAt),
    deploys: preparationState(surfacePreparation(db, deploysSurface), read, observedAt),
    sessionCount,
    hosts: hostPopulation ? readHostCoverage(db, read, hostPopulation) : [],
    ...(issueGap === undefined ? {} : { issueGap }),
    ...(read.walkGap === undefined ? {} : { walkGap: read.walkGap }),
    ...(issueTree && { issueTree }),
    ...(read.membershipReason && { membershipReason: read.membershipReason }),
    refreshError: read.receipt.refreshError,
  };
}

/** The sources after the Pulls reader refused to read this generation. */
export function pullsRefused(sources: OverviewSources): OverviewSources {
  const { pulls } = sources;
  const reason =
    pulls.state === "missing" || pulls.state === "behind"
      ? pulls.reason
      : "its refresh has not finished";
  return { ...sources, pulls: { state: "missing", reason } };
}

/**
 * The sources the production step's answer sets: the merges it cannot place, with each reason,
 * and how many merges it answered for. A merge it cannot place is answered too, so a check-in
 * whose only merges are not known is not a production 0.
 */
export function productionSources(
  production: Production
): Pick<OverviewSources, "productionNotKnown" | "productionRecorded" | "productionUnknown"> {
  const { inProduction, partly, waiting, notKnown } = production.counts;
  return {
    productionNotKnown: { merges: notKnown, reasons: production.reasons },
    productionRecorded: inProduction + partly + waiting + notKnown,
    ...(production.unknownReason ? { productionUnknown: production.unknownReason } : {}),
  };
}

/** The receipt cutoff at which to read the Overview's own tables. */
export function tablesObserved(sources: OverviewSources, observedAt: number) {
  return sources.overview.state === "missing" ? observedAt : sources.overview.observed;
}

const calendarDay = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  timeZone: "UTC",
});
const time = (at: number) =>
  `${calendarDay.format(at)} ${new Date(at).toISOString().slice(11, 16)} UTC`;

/**
 * The gap of `data`, a source in the words of the block that reads it, for a figure whose records
 * start at `start` and end at the cut `to`: how old its data is, and from which day its data is
 * complete when that day is after `start`. A figure that reads every earlier record, such as a
 * state at the cut, leaves `start` out.
 */
function gap(
  source: SourceState,
  data: string,
  to: number,
  start = Number.NEGATIVE_INFINITY
): string | null {
  if (source.state === "missing") return `${data} is not ready: ${source.reason}.`;
  const behind =
    source.state === "behind"
      ? `${data} is from ${time(source.observed)}: ${source.reason}.`
      : null;
  const { completeFrom } = source;
  const loading =
    completeFrom === null || completeFrom <= start
      ? null
      : completeFrom > to
        ? `${data} is still loading: no day up to ${time(to)} is complete yet.`
        : `${data} is complete only from ${calendarDay.format(completeFrom)}; earlier days are still loading.`;
  return [behind, loading].filter((text) => text !== null).join(" ") || null;
}

function through(sources: readonly SourceState[], to: number) {
  const live = sources.flatMap((source) => (source.state === "current" ? [source.observed] : []));
  const older = sources.flatMap((source) => (source.state === "behind" ? [source.observed] : []));
  const times = live.length > 0 ? live : older;
  return new Date(Math.min(to, ...times)).toISOString();
}

/**
 * The claim of a count of `recorded` records of the selection's issues (the issues themselves,
 * their sessions or their changes) when the issue snapshots may not prove which issues those are:
 * a recorded 0 is unknown with the reason, as no receipt proves it is a 0. `claimsFor` already
 * made a positive count partial with that reason.
 */
export function issueCountClaim(
  claim: Coverage,
  issueGap: string | undefined,
  recorded: number
): Coverage {
  if (issueGap === undefined || recorded !== 0 || claim.state === "unknown") return claim;
  return { ...claim, state: "unknown", through: null, detail: issueGap };
}

/**
 * The claim of every Overview figure from its sources' states, by the claim table in the
 * Overview README. A source that is not current never gives `complete`.
 */
export function claimsFor(sources: OverviewSources, context: ClaimContext): Claims {
  const { sessions, sessionCount, overview, pulls, hosts, issueTree, refreshError } = sources;
  const hours: SourceState = sources.hours ?? {
    state: "missing",
    reason: "the issue rows that hold them were not read",
  };
  const deploys: SourceState = sources.deploys ?? {
    state: "missing",
    reason: "the last refresh did not prepare it",
  };
  const { to, checkpoint, retainedFrom } = context;
  const listsStart = Math.min(context.from, checkpoint ?? context.from);
  const workData = gap(overview, "The work data", to);
  const checkinData = gap(overview, "The check-in data", to, listsStart);
  const treeGap = issueTree?.detail ?? null;
  const treeUnknown = issueTree?.state === "unknown" ? treeGap : null;
  const pullData = gap(pulls, "The pull request data", to);
  const pullLists = gap(pulls, "The pull request data", to, listsStart);
  const productionData = gap(deploys, "The production data", to, listsStart);
  const hourData = gap(hours, "The agent hours", to, listsStart);
  const noSessions =
    sessions.state === "current"
      ? null
      : "The read model has no session periods for the data it shows.";
  const unverifiedEmptySessionCount =
    sessionCount?.recorded === 0 && !sessionCount.membershipComplete;
  const unknownSessionCount = unverifiedEmptySessionCount
    ? unverifiedSessionMembershipReason
    : noSessions;
  const lagging = hosts
    .filter(laggingHost)
    .map(({ host, through: read, detail }) =>
      [
        read === null
          ? `${host}: no agent records read.`
          : `${host}: agent records read through ${time(Date.parse(read))}.`,
        detail,
      ]
        .filter((text) => text !== null)
        .join(" ")
    );
  const early =
    checkpoint !== undefined && retainedFrom != null && checkpoint < retainedFrom
      ? `The checkpoint is before ${time(retainedFrom)}. The service keeps no earlier comments or documents.`
      : null;
  const noIssues = context.experiments ? "Experiments have no issue records." : null;
  const noIssueFacts = noIssues ?? treeUnknown;
  const missing = (source: SourceState, words: string | null) =>
    source.state === "missing" ? words : null;
  const count = new Intl.NumberFormat("en-GB").format;
  const failed = refreshError
    ? "The latest data refresh failed, so changes after that time are not shown."
    : null;
  const unknownPulls =
    [
      sources.pullsUnknown
        ? `${count(sources.pullsUnknown)} pull requests linked to the selection have no known state at ${time(to)}, so these lists can miss some of them.`
        : null,
      sources.pullsBehind
        ? `${count(sources.pullsBehind.count)} pull requests changed after ${time(Date.parse(sources.pullsBehind.since))} and are shown as last read.`
        : null,
    ]
      .filter((text) => text !== null)
      .join(" ") || null;
  const credit = sources.pullsRead?.coverage.find(
    ({ source }) => source === pullsCoverageSources.credit
  );
  const creditGap = credit && credit.state !== "complete" ? pullCreditCoverageReason : null;
  const detailOf = (gaps: readonly (string | null)[]) =>
    gaps.filter((text) => text !== null).join(" ");
  const mergeCreditGap = sources.pullsRead?.mergeCreditGap ?? null;
  // A figure that counts the selection's issues, or the sessions, pull requests and records linked
  // to them, is complete only when the issue-snapshot receipt proves which issues belong to it.
  const issueGap = noIssues === null ? (sources.issueGap ?? null) : null;
  const pullList = (
    observed: number | undefined,
    timing: string | null,
    attributionGap: string | null = null
  ) => {
    const gaps = [timing, unknownPulls, creditGap, attributionGap, issueGap];
    if ((creditGap !== null || attributionGap !== null || issueGap !== null) && observed === 0) {
      const unknown = detailOf(gaps);
      return { source: { state: "missing", reason: unknown } as const, unknown, gaps };
    }
    return { source: pulls, unknown: missing(pulls, pullData), gaps };
  };
  const merged = pullList(sources.pullsRead?.counts.merged, pullLists, mergeCreditGap);
  const open = pullList(sources.pullsRead?.counts.open, pullData);
  // The card states the not-known count and each reason under its own figure, so this gap says
  // only what the card cannot: that the answer covers this selection's merges and no others.
  const notPlaced =
    sources.productionNotKnown && sources.productionNotKnown.merges > 0
      ? "Production is answered for the merges of this selection, not read for the rest, so it is not a count for a whole repository."
      : null;
  // The production line counts the selection's merges, so its 0 is unknown wherever the merged
  // count's 0 is: when merge credit or the issue gap can hide merges.
  const productionGaps = [
    pullLists,
    productionData,
    unknownPulls,
    notPlaced,
    creditGap,
    issueGap,
    treeGap,
    mergeCreditGap,
  ];
  const productionZero =
    [creditGap, issueGap, treeGap, mergeCreditGap].some((gap) => gap !== null) &&
    sources.productionRecorded === 0
      ? detailOf(productionGaps)
      : null;

  const figure = (
    source: string,
    states: readonly SourceState[],
    unknown: string | null,
    gaps: readonly (string | null)[]
  ): Coverage => {
    if (unknown !== null)
      return { source, host: null, through: null, state: "unknown", detail: unknown };
    const detail = detailOf(gaps);
    return {
      source,
      host: null,
      through: through(states, to),
      state: detail ? "partial" : "complete",
      detail: detail || null,
    };
  };
  const line = (
    source: string,
    parts: readonly [SourceState, string | null][],
    more: readonly (string | null)[] = []
  ) => {
    const gaps = [...parts.map(([, words]) => words), ...more, treeGap, failed];
    return figure(
      source,
      parts.map(([state]) => state),
      noIssueFacts ?? (parts.every(([state]) => state.state === "missing") ? detailOf(gaps) : null),
      gaps
    );
  };
  const checkin = "Dispatch check-in";
  const work = "Dispatch issue snapshots";
  const pullRequests = "GitHub pull requests";
  const pageRecords = figure(checkin, [overview], noIssueFacts ?? missing(overview, checkinData), [
    treeGap,
    checkinData,
    early,
    issueGap,
  ]);
  // The forecast test reads every prepared snapshot at the cut, not the selection's issues.
  const workFigure = figure(work, [overview], noIssueFacts ?? missing(overview, workData), [
    workData,
    treeGap,
  ]);
  const scopedWork = figure(work, [overview], noIssueFacts ?? missing(overview, workData), [
    workData,
    treeGap,
    issueGap,
  ]);
  return {
    issues: figure("Dispatch issues", [], treeUnknown, [
      issueGap,
      treeGap,
      workData && `${workData} The count may include issues created after ${time(to)}.`,
    ]),
    // A root that the tree read cannot verify leaves the linked sessions unknown for its reason,
    // as it leaves every other figure of the selection's issues.
    sessions: figure(
      "session periods",
      [sessions],
      treeUnknown ?? unknownSessionCount ?? sources.membershipReason ?? null,
      [
        treeGap,
        lagging.length > 0
          ? `The count can miss sessions on hosts whose agent records are not complete. ${lagging.join(" ")}`
          : null,
        issueGap,
      ]
    ),
    hosts: figure("transcripts", [sessions], noSessions, [
      lagging.length > 0
        ? "The lists leave out work done on these hosts after the time shown for each."
        : null,
    ]),
    merged: figure(pullRequests, [merged.source], noIssueFacts ?? merged.unknown, [
      ...merged.gaps,
      treeGap,
    ]),
    production: figure(
      `${pullRequests} and deploy records`,
      [pulls, deploys],
      noIssueFacts ??
        missing(pulls, pullData) ??
        missing(deploys, productionData) ??
        sources.productionUnknown ??
        productionZero,
      productionGaps
    ),
    finished: figure(checkin, [overview], noIssueFacts ?? missing(overview, checkinData), [
      treeGap,
      checkinData,
      early,
      issueGap,
    ]),
    records: pageRecords,
    checkpoint: figure(
      checkin,
      [overview],
      noIssues ??
        (overview.state === "missing"
          ? `The comment history is not ready: ${overview.reason}. You can still set a checkpoint.`
          : null),
      [checkinData, early]
    ),
    openPulls: figure(pullRequests, [open.source, overview], noIssueFacts ?? open.unknown, [
      ...open.gaps,
      treeGap,
      workData && `The open prerequisites are not known. ${workData}`,
    ]),
    counts: scopedWork,
    series: scopedWork,
    forecast: workFigure,
    shouldMove: figure(
      work,
      [overview],
      noIssueFacts ??
        missing(overview, workData) ??
        (sources.shouldMoveBeforeFirst !== undefined
          ? `The checkpoint is before ${time(sources.shouldMoveBeforeFirst)}, the oldest issue event these records hold, so the issues with no change since the checkpoint cannot be told from those the records reach no event for.`
          : null),
      [
        treeGap,
        workData,
        issueGap,
        sources.priorityUnknown
          ? `${count(sources.priorityUnknown)} ${sources.priorityUnknown === 1 ? "issue of the selection has" : "issues of the selection have"} no known priority at ${time(to)}, so this list can miss some of them.`
          : null,
        sources.statusWithheld
          ? `The current issue tree withholds the status of ${count(sources.statusWithheld)} critical or high ${sources.statusWithheld === 1 ? "issue that nobody claims, so this list leaves it" : "issues that nobody claims, so this list leaves them"} out.`
          : null,
      ]
    ),
    // The hosts figure already says once that the lists leave out work on a lagging host, and
    // the hours are one of those lists, so this figure states its own source's gap and whether
    // the receipt and the walk over the parents prove which issues each row's tree holds.
    agentHours: figure(
      "session hours",
      [hours],
      noIssueFacts ?? sources.membershipReason ?? missing(hours, hourData),
      [hourData, treeGap, issueGap, noIssues === null ? (sources.walkGap ?? null) : null]
    ),
    doneThrough: line(
      `${pullRequests} and ${checkin}`,
      [
        [merged.source, pullLists],
        [overview, checkinData],
      ],
      [early, unknownPulls, creditGap, mergeCreditGap]
    ),
    notMergedThrough: line(
      `${pullRequests} and ${work}`,
      [
        [open.source, pullData],
        [overview, workData],
      ],
      [unknownPulls, creditGap]
    ),
    recordsThrough: line(checkin, [[overview, checkinData]]),
    workThrough: line(work, [[overview, workData]]),
  };
}
