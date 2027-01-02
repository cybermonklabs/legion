import { Database, SQLiteError } from "bun:sqlite";
import {
  replicaStatusUnavailable,
  sessionsBeingAddedSource,
  spanMembershipSource,
} from "../../shared/contract";
import { experimentKeyedSessions } from "../sources/experiments";
import { dispatchAncestorCap, dispatchMarkerId, memberKeyedSessions } from "../sources/queries";
import {
  ReplicaCutError,
  replicaProofStampPrefix,
  replicaRefreshFailure,
  requireReplicaScope,
  unavailableReplicaStatus,
  withReplicaScope,
} from "../sources/replica";
import { type SpanCoverage, spanReadDetail } from "../sources/spans";
import {
  HostCoverageError,
  type HostCoverageStatus,
  isRecoveryReadFailure,
  openLoadReason,
  operatorCause,
  recoveryFailureSummary,
  SessionCoverageError,
  StoreUnavailableError,
  UnreadIssuesError,
  UnreadSessionsError,
} from "../sources/store";
import type {
  Evidence,
  LinkCoverage,
  MarkerRecord,
  PriorIntervalRevision,
  ReadCut,
  RecoverableWorkCut,
  RecoverableWorkProof,
  RecoveryReadOperation,
  RejectedLink,
  SessionIntervals,
  SessionKey,
  SessionRowNote,
  Sources,
  TranscriptSpan,
  VisibleProject,
  WorkReplacementCandidate,
} from "../sources/types";
import { keepsVisibleRows } from "../sources/visibility";
import {
  type ActivityPointCache,
  loadActivityPoints,
  loadActivityPointsSlice,
  publishActivityIndex,
  type SliceLimits,
} from "./activity-index";
import { stampCommit } from "./commit-stamp";
import { recordExperimentRefusal } from "./experiment-refusals";
import {
  holdIssueTimelineVisibility,
  IssueTimelineReadError,
  issueTimelineCheckpoint,
  issueTimelineHistoryProjects,
  issueTimelineRefusal,
  issueTimelineVisibility,
  recordIssueTimelineWithdrawalScope,
  requireIssueTimelineReceipt,
  restoreIssueTimelineVisibility,
  retainLegacyIssueTimelineVisibility,
  stageIssueTimeline,
} from "./issue-timeline";
import { issueTreeSource, stageIssueTree, unplacedIssuesDetail } from "./issue-tree";
import {
  adoptLegacyReplicaRecovery,
  coreReplicaRead,
  pendingReplicaSources,
  publishCoreReplicaRead,
} from "./replica-recovery";
import { type Migration, migrate, rawWorkTables, tableColumns, tables } from "./schema";
import {
  createSpanStager,
  mergeClaimPeriods,
  publishSessionSpans,
  StaleSessionSpansError,
  sessionSpans,
  stageSessionSpansSql,
} from "./session-spans";
import {
  announcePublished,
  prepareSurfaces,
  type RefreshStep,
  readFailureCause,
  surfaceGenerationRead,
  surfacePreparation,
  surfaceStepBudgetMs,
  type WriteGeneration,
  writeSurfaces,
} from "./surface-steps";
import {
  prepareWorkComparison,
  publishProjectWorkFalls,
  stageCommonWorkMembers,
  stageProjectWorkDays,
  workDayMs,
} from "./work-comparison";
import {
  createSavedWorkExtent,
  createWorkStager,
  currentWorkHistory,
  publishWorkSums,
  stageKeptRows,
  stageKeptWork,
  stageWorkHistorySql,
  stageWorkSumsSql,
} from "./work-sums";

export { type Migration, migrate } from "./schema";
export {
  type PartialWrite,
  type RefreshStep,
  readFailureCause,
  type SurfacePreparation,
  type SurfaceStepContext,
  surfacePreparation,
  surfaceStepBudgetMs,
  type WriteGeneration,
} from "./surface-steps";

/**
 * The statements `db.query` keeps prepared on each connection. Bun keeps 20, fewer than one
 * Experiment read runs, so each read prepared its longest statements again and preparing took
 * most of its time. Bun reads this value when it caches a statement, so it holds for every
 * connection of the process.
 */
export const queryCacheStatements = 256;
Database.MAX_QUERY_CACHE_SIZE = Math.max(Database.MAX_QUERY_CACHE_SIZE, queryCacheStatements);

const utc = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});

/**
 * The start of the coverage note for a project whose stage marks are missing since `since`. A
 * reader finds a note's project by this start and the project's `stage_marks_missing` row, so it
 * never parses the note.
 */
export function stageMarksMissingStart(project: string, since: number) {
  return `Stage marks of ${project} are missing since ${utc.format(since)} UTC: `;
}
/**
 * The coverage note for a project whose stage marks the writer could not read since `since`. With
 * `unread`, this refresh read the project and the store answered for every issue but that many, so
 * the note gives the count; it says the other issues are current only when there are others, which
 * `of` gives as the number of issues the read asked for. Without `unread`, the project has no marks.
 * The log line that names the unread issues takes at most `unreadKeysPerLine` keys, so one
 * project's keys cannot make an unbounded line, and it is written after the publish commits.
 */
export function stageMarksMissingDetail(
  project: string,
  since: number,
  cause: string,
  unread?: { issues: number; of: number }
) {
  const start = `${stageMarksMissingStart(project, since)}${cause}.`;
  if (unread === undefined) return start;
  const count = `${unread.issues} of ${unread.of} issue${unread.of === 1 ? "" : "s"} of ${project}`;
  if (unread.issues >= unread.of) return `${start} ${count} had no answer in this refresh.`;
  return `${start} ${count} had no answer in this refresh; the other issues' marks are from it.`;
}

const unreadKeysPerLine = 50;

const evidenceOrder: readonly Evidence[] = ["title", "folder", "parent", "claim", "other"];

/**
 * How long a refresh leaves an issue out of its stage reads after the store refused it for memory.
 * Each refused read costs the store the memory it was short of, and the issues it refuses change
 * only when the store or the issue changes, which a day's wait would hold too long and a refresh's
 * wait would not spare at all.
 */
export const stageRetryMs = 3_600_000;

/** The note's cause for an issue this refresh did not ask for, because the store refused it. */
const refusedForMemory = "the store refused the read because it ran out of memory (ClickHouse 241)";

function revisionRetreated(revision: string, saved: string | null): boolean {
  return (
    saved !== null &&
    /^\d+$/.test(revision) &&
    /^\d+$/.test(saved) &&
    BigInt(revision) < BigInt(saved)
  );
}

export interface TimeRange {
  from: number;
  to: number;
  observedAt?: number;
  clockBoundMs?: number | null;
}
export interface Generation {
  id: string;
  from: number;
  to: number;
  observedAt: number;
  publishedAt: number;
  refreshError: string | null;
}
/** Settings a test can narrow; a deployment uses the defaults. */
export interface RefreshOptions {
  /** The release that runs this refresh: a new one asks again for every refused issue. */
  revision?: string;
  /** The clock the refresh reads for a wait that is not part of its own window. */
  now?: () => number;
  /** The time a surface's preparation and write may take together (`surfaceStepBudgetMs`). */
  surfaceBudgetMs?: number;
  /** The most sessions one refresh adds that were no members before (`newMemberRefreshLimit`). */
  newMemberLimit?: number;
  /** Called with each stage's name as the refresh starts it. Each name is in
   * `refreshOperations`; a refresh can skip a stage, read coverage early or late, and read
   * recovery proofs twice, so the calls do not always follow the list's order. */
  onOperation?: (operation: string) => void;
}
export interface ReadModel {
  db: Database;
  current(): Generation | null;
  failure(): string | null;
  /** The median time of the recent refreshes, from cut to publication, or null before the first. */
  usualRefreshMs(): number | null;
  hasTimelineIndexes(generation: string): boolean;
  /** The packed activity points of `generation` when loaded; reads fall back to SQLite. */
  activityPointsFor(generation: string): ActivityPointCache | undefined;
  /** The saved generation's points could be loaded and are not: the worker loads them. */
  pointsBehind(): boolean;
  /**
   * Loads the saved generation's points in slices, if its indexes are prepared, and awaits
   * `yieldTurn` between slices so the worker's requests run; a load already running is returned,
   * not repeated. `limits` bounds each slice (2,000 sessions or 8 ms by default).
   */
  loadPoints(options?: { yieldTurn?: () => Promise<void>; limits?: SliceLimits }): Promise<void>;
  close(): void;
}
export interface Model extends ReadModel {
  lastPublishMs(): number | null;
  ensureTimelineIndexes(): boolean;
  hasCertifiedGeneration(): boolean;
  /**
   * Whether the saved generation's experiment rows were read with `sources`' experiment definition
   * (`Sources.experimentDefinition`), by a writer that kept it.
   */
  sameExperimentSource(sources: Sources): boolean;
  refresh(
    sources: Sources,
    range: TimeRange,
    signal: AbortSignal,
    /** The surfaces' refresh steps, or the function that builds them from the writer's settings:
     * the refresh calls it after it validates the cut, so a bad setting fails the refresh and is
     * recorded as one. */
    steps?: readonly RefreshStep[] | (() => readonly RefreshStep[]),
    options?: RefreshOptions
  ): Promise<Generation>;
}

type ObservedCut = ReadCut & { observedAt: number };

/** The stages of a refresh, in the order a refresh with recovery proofs starts them. */
export const refreshOperations: readonly string[] = [
  "validating the refresh cut",
  "checking the store replica",
  "preparing the read model",
  "reading project visibility",
  "reading issues",
  "reading session changes",
  "reading memberships",
  "reading experiment memberships",
  "reading which sessions the store shows",
  "reading classifier revisions",
  // A refresh that reads recovery proofs reads coverage here; one that does not reads it after
  // the stage marks. The warming words show the furthest step, so the step never goes back.
  "reading coverage",
  "reading recoverable classifier proofs",
  "reading markers",
  "reading stage marks",
  "reading activity",
  "reading the first partial minute of activity",
  "reading transcript spans",
  "reading classifier intervals",
  "certifying measured sessions",
  "recovering classifier intervals",
  "preparing surface data",
  "rechecking the store replica",
  "publishing the generation",
];

/** How many recent refreshes give the usual refresh time. */
const recentRefreshes = 9;

const stageBatchRows = 10_000;

const refreshFailure = "The activity data refresh failed.";
const hostRefusal = "The transcript store did not prove ";
const receiptError = `CASE WHEN refresh_error IS NULL THEN NULL
  WHEN substr(refresh_error, 1, ${hostRefusal.length}) = '${hostRefusal}' THEN refresh_error
  WHEN substr(refresh_error, 1, ${issueTimelineRefusal.length}) = '${issueTimelineRefusal}' THEN refresh_error
  WHEN refresh_error = '${replicaRefreshFailure}' THEN refresh_error
  ELSE '${refreshFailure}' END AS refreshError`;

const hostRefusalWords: Record<HostCoverageStatus, string> = {
  no_baseline: "no committed load before the cut",
  generation_changed: "its loads before the cut changed during the read",
  open_load: openLoadReason,
};

function hostRefusalReason(error: HostCoverageError) {
  const waited =
    error.waitedMs > 0
      ? ` after ${Math.round(error.waitedMs / 1_000).toLocaleString("en-US")} s of waiting`
      : "";
  const hosts = new Map<string, string[]>();
  for (const { host, status } of error.hosts)
    hosts.set(host, [
      ...(hosts.get(host) ?? []),
      `${hostRefusalWords[status]}${status === "open_load" ? waited : ""}`,
    ]);
  const named = [...hosts].map(([host, words]) => `${host} at the cut (${words.join("; ")})`);
  return `${hostRefusal}${named.join(", ")}, so the activity data refresh failed.`;
}

function readModel(db: Database, preload = false): ReadModel {
  const refreshTimes = db.query<{ took: number }, []>(
    "SELECT took_ms AS took FROM refresh_times ORDER BY took_ms"
  );
  const read = db.query<
    Generation,
    []
  >(`SELECT id, start_at AS "from", end_at AS "to", observed_at AS observedAt,
    published_at AS publishedAt, ${receiptError} FROM generation WHERE id IS NOT NULL`);
  const failure = db.query<{ refreshError: string | null }, []>(
    `SELECT ${receiptError} FROM generation`
  );
  const prepared = db.query<{ id: string }, []>(
    "SELECT generation_id AS id FROM timeline_index_generation"
  );
  // The points of `generation`, if it is the saved generation and its indexes are prepared. In a
  // transaction of its own, so the check and the load read one snapshot.
  const load = db.transaction((generation: string) => {
    if (read.get()?.id !== generation || prepared.get()?.id !== generation) return undefined;
    return { id: generation, points: loadActivityPoints(db) };
  });
  // One slice of `generation`'s points, with the same check, so slices read across several
  // transactions all come from that generation; false when the generation is no longer saved.
  const slice = db.transaction(
    (
      generation: string,
      cache: ActivityPointCache,
      after: readonly [string, string] | null,
      limits: SliceLimits
    ): { current: boolean; next: [string, string] | null } => {
      if (read.get()?.id !== generation || prepared.get()?.id !== generation)
        return { current: false, next: null };
      return { current: true, next: loadActivityPointsSlice(db, cache, after, limits) };
    }
  );
  let loaded = preload
    ? (() => {
        const current = read.get();
        return current ? load(current.id) : undefined;
      })()
    : undefined;
  let loading: Promise<void> | undefined;
  return {
    db,
    current: () => read.get(),
    failure: () => failure.get()?.refreshError ?? null,
    hasTimelineIndexes: (generation) => prepared.get()?.id === generation,
    usualRefreshMs() {
      const times = refreshTimes.all().map(({ took }) => took);
      const middle = Math.floor(times.length / 2);
      if (times.length === 0) return null;
      return times.length % 2 === 1
        ? (times[middle] ?? null)
        : ((times[middle - 1] ?? 0) + (times[middle] ?? 0)) / 2;
    },
    // A read never loads points itself, so no request waits for the load; reads before the
    // worker has a generation's points, or of an older generation, read SQLite.
    activityPointsFor: (generation) => (loaded?.id === generation ? loaded.points : undefined),
    pointsBehind() {
      if (!preload) return false;
      const current = read.get()?.id;
      return current !== undefined && loaded?.id !== current && prepared.get()?.id === current;
    },
    loadPoints({ yieldTurn = nextTurn, limits = pointsSlice } = {}) {
      const current = read.get()?.id;
      if (!preload || current === undefined || loaded?.id === current) return Promise.resolve();
      // Each slice stops at its time budget, and the worker's event loop turns before each slice,
      // so a request that arrives during a slice runs before the next one. The 1 s check starts a
      // load from a timer, and Bun runs an immediate queued from a timer before it reads IPC, but
      // one queued from an immediate after it; the turn before the first slice makes every turn
      // after a slice one that reads IPC.
      loading ??= (async () => {
        const cache: ActivityPointCache = new Map();
        let after: [string, string] | null = null;
        do {
          await yieldTurn();
          const step: { current: boolean; next: [string, string] | null } = slice(
            current,
            cache,
            after,
            limits
          );
          if (!step.current) return;
          after = step.next;
        } while (after !== null);
        loaded = { id: current, points: cache };
      })().finally(() => {
        loading = undefined;
      });
      return loading;
    },
    close: () => db.close(),
  };
}

// A background points load's slice: at most 2,000 sessions or 8 ms, whichever comes first.
const pointsSlice: SliceLimits = { sessions: 2_000, budgetMs: 8 };

// The event loop turns, so IPC messages that arrived during a slice are handled first.
const nextTurn = () => new Promise<void>((resolve) => setImmediate(resolve));

/**
 * How long a read-model connection waits for a lock before it fails. When the last connection
 * closes, SQLite removes the WAL index, and the next connection to open the file rebuilds it
 * (WAL recovery). Read workers that start together then wait for that one instead of failing
 * with SQLITE_BUSY_RECOVERY.
 */
export const busyTimeoutMs = 5_000;

/**
 * The writer's page cache, in KiB, while it publishes a generation. The publish rewrites indexes
 * whose pages a smaller cache writes out and reads back many times. The writer sets this size only
 * for the publish and its resting size again after it, so the memory is used only during a publish.
 */
export const publishCacheKiB = 1024 * 1024;

/**
 * A read-only connection. `preload`: load the saved generation's packed activity points at once,
 * as a model-lane read worker does; a store-lane worker or a surface child, which reads no
 * points, reads SQLite instead and holds no copy of them.
 */
export function openReadModel(path: string, { preload = true } = {}): ReadModel {
  const db = new Database(path, { readonly: true, strict: true });
  try {
    db.run(`PRAGMA busy_timeout = ${busyTimeoutMs}`);
    return readModel(db, preload);
  } catch (error) {
    db.close();
    throw error;
  }
}

/**
 * A session the store shows no row of a committed batch for at the cut keeps its last data, but not
 * for ever: in the third refresh in a row without a row, or an hour after the first, it leaves (a
 * load takes less).
 */
export const heldRefreshLimit = 3;
export const heldTimeLimitMs = 60 * 60_000;

const heldTime = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});

/**
 * Why the store showed a held session no row of a committed batch at the cut:
 * - `loading`: no committed batch named it; its first rows had not loaded.
 * - `replaced`: a committed batch named it, and every row the store holds of it is of a batch the cut
 *   did not commit.
 * - `rowless`: a committed batch named it, and the store holds no session row of it.
 * - `membership`: a committed row survives, but the current read could not prove membership.
 */
export type HeldReason = "loading" | "replaced" | "rowless" | "membership";

/** The coverage source of the sessions of each held reason. */
export const heldSessionsSource: Record<HeldReason, string> = {
  loading: "sessions loading",
  replaced: "sessions replaced after the cut",
  rowless: "sessions with no session row",
  membership: "session membership uncertain at the cut",
};

/** The coverage line for the sessions of one host that a refresh kept with their last data. */
export function heldSessionsDetail(
  host: string,
  sessions: number,
  dataAt: number,
  reason: HeldReason = "loading"
) {
  const count = sessions === 1 ? "1 session" : `${sessions.toLocaleString("en-US")} sessions`;
  const were = sessions === 1 ? "was" : "were";
  const their = sessions === 1 ? "its" : "their";
  const why = {
    loading: `${were} loading`,
    replaced: `${were} named by a committed batch and the store holds only later session rows`,
    rowless: `${were} named by a batch the cut committed, but the store holds no session row of ${sessions === 1 ? "it" : "them"}`,
    membership: `${were} missing from the read and their membership at the cut could not be proved`,
  }[reason];
  return `${count} on ${host} ${why}; the page shows ${their} data of ${heldTime.format(dataAt)} UTC.`;
}

/** The most sessions one session row line names; it counts the rest. */
export const sessionRowNamesLimit = 20;

function namedSessions(sessions: readonly string[]) {
  const shown = sessions.slice(0, sessionRowNamesLimit).join(", ");
  const more = sessions.length - sessionRowNamesLimit;
  return more > 0 ? `${shown}, and ${more.toLocaleString("en-US")} more` : shown;
}

/**
 * The coverage line for sessions of one host whose transcript values are incomplete at the cut:
 * - `approximate`: an earlier committed row proves the session's existence. The page shows its
 *   newest transcript times clipped to the cut.
 * - `approximate_membership`: the page uses the membership metadata of an older committed row.
 * - `approximate_both`: both the transcript times and the membership metadata are approximate.
 * - `replaced`: a committed batch names the session and only rows from outside the cut survive.
 *   Its span at the cut is unknown.
 * - `rowless`: a batch the cut committed names the session, but the store holds no session row of
 *   it; its span at the cut is unknown.
 */
export function sessionRowsDetail(
  state:
    | SessionRowNote["state"]
    | "approximate_membership"
    | "approximate_both"
    | "loading"
    | "unknown_membership"
    | "linked_loading"
    | "linked_replaced"
    | "linked_rowless",
  host: string,
  sessions: readonly string[]
) {
  const one = sessions.length === 1;
  const count = one ? "1 session" : `${sessions.length.toLocaleString("en-US")} sessions`;
  const their = one ? "its" : "their";
  const names = namedSessions(sessions);
  if (state === "approximate_membership" || state === "approximate_both") {
    const span =
      state === "approximate_both" ? " and clips the newest transcript times to the cut" : "";
    return `On ${host}, ${count} ${one ? "uses" : "use"} older committed membership metadata${span}, so ${their} values are approximate: ${names}.`;
  }
  if (state === "approximate")
    return `On ${host}, the store could not prove the session row at the cut for ${count}. When both endpoints are recorded, the page shows the newest times clipped to the cut as approximate: ${names}.`;
  if (state === "unknown_membership")
    return `On ${host}, the older committed rows could not establish experiment membership at the cut for ${count}: ${names}.`;
  if (state === "linked_loading" || state === "linked_replaced" || state === "linked_rowless") {
    const why = {
      linked_loading: "the store has no committed session row yet",
      linked_replaced: "the store holds only later session rows",
      linked_rowless: "a committed batch names the session but the store holds no session row",
    }[state];
    return `On ${host}, ${count} ${one ? "has an issue link" : "have issue links"}, but ${why}. Activity at the cut is unknown for ${names}.`;
  }
  const unknown = `so ${their} ${one ? "span" : "spans"} at the cut ${one ? "is" : "are"} unknown: ${names}.`;
  if (state === "replaced")
    return `On ${host}, the store has only later session rows for ${count} named by a committed batch, ${unknown}`;
  if (state === "loading")
    return `On ${host}, the store has no committed session row for ${count}, ${unknown}`;
  return `On ${host}, a batch the cut committed names ${count}, but the store holds no session row of ${one ? "it" : "them"}, ${unknown}`;
}

/** The reason a row uses approximate values, keeps earlier data, or lacks a span at the cut. */
export function readSessionCutCoverage(
  db: Database,
  generation: string,
  host: string,
  sessionId: string
) {
  return readSessionCutCoverages(db, generation, [{ host, sessionId }]).get(
    `${host}\u0000${sessionId}`
  );
}

/**
 * `readSessionCutCoverage` of each of `sessions` that has a note, keyed by
 * `${host}\u0000${sessionId}`. A read lists every session it shows, so the lookup takes them all in
 * one statement: a statement per session would make the read's cost grow with its sessions.
 */
export function readSessionCutCoverages(
  db: Database,
  generation: string,
  sessions: readonly SessionKey[]
) {
  type Note =
    | { state: "held"; reason: HeldReason; dataAt: number }
    | { state: "approximate" | "unknown"; reason: Parameters<typeof sessionRowsDetail>[0] };
  const coverage = new Map<string, { state: Note["state"]; detail: string }>();
  if (
    sessions.length === 0 ||
    !db.query("SELECT 1 FROM sqlite_schema WHERE name = 'session_cut_notes'").get()
  )
    return coverage;
  const rows = db
    .query<Note & { host: string; sessionId: string }, [string, string]>(
      `SELECT n.host, n.session_id AS sessionId, n.state, n.reason, n.data_at AS dataAt
       FROM json_each(?1) k JOIN session_cut_notes n
         ON n.host = json_extract(k.value, '$[0]') AND n.session_id = json_extract(k.value, '$[1]')
       WHERE n.generation_id = ?2`
    )
    .all(JSON.stringify(sessions.map(({ host, sessionId }) => [host, sessionId])), generation);
  for (const row of rows)
    coverage.set(`${row.host}\u0000${row.sessionId}`, {
      state: row.state,
      detail:
        row.state === "held"
          ? heldSessionsDetail(row.host, 1, row.dataAt, row.reason)
          : sessionRowsDetail(row.reason, row.host, [row.sessionId]),
    });
  return coverage;
}

/** The coverage source of the sessions shown with approximate values (`sessionRowsDetail`). */
export const approximateSessionsSource = "approximate session rows";
/** The coverage source of the sessions whose span at the cut is unknown (`sessionRowsDetail`). */
export const unknownSessionsSource = "sessions unknown at the cut";

/**
 * The coverage line for the sessions of one host whose points a refresh kept from an earlier
 * generation, because the store changed them after the refresh's cut.
 */
export function changedAfterCutDetail(host: string, sessions: number, dataAt: number) {
  const count = sessions === 1 ? "1 session" : `${sessions.toLocaleString("en-US")} sessions`;
  const their = sessions === 1 ? "its" : "their";
  return `${count} on ${host} changed in the store after this refresh's cut; the page shows ${their} activity of ${heldTime.format(dataAt)} UTC.`;
}

/**
 * The coverage line for the sessions of one host that a first refresh has no points for, because
 * the store changed them after its cut.
 */
export function unknownAfterCutDetail(host: string, sessions: number) {
  const count = sessions === 1 ? "1 session" : `${sessions.toLocaleString("en-US")} sessions`;
  return `${count} on ${host} changed in the store after this refresh's cut; ${sessions === 1 ? "its" : "their"} activity is unknown.`;
}

/**
 * The most sessions that one refresh adds as members that were no members of the last generation.
 * A refresh reads each new member's whole window (its activity, compactions and intervals), so a
 * jump of many new issue links would make one refresh, and the Timeline step after it, too long.
 * The others wait for the next refreshes, the newest work first.
 */
export const newMemberRefreshLimit = 3_000;

const waitingTables = [
  "memberships",
  "membership_claims",
  "experiment_memberships",
  "experiment_label_ties",
] as const;
/** The stored evidence of an experiment member that only the span view names. */
const spanMemberEvidence = JSON.stringify(["experiment_tag"]);

function experimentDefinitionOf(sources: Sources) {
  return sources.experiments ? (sources.experimentDefinition ?? null) : null;
}

/** The coverage line for the sessions that got an issue and that a later refresh adds. */
export function waitingMembersDetail(sessions: number, limit: number) {
  const count = sessions === 1 ? "1 session" : `${sessions.toLocaleString("en-US")} sessions`;
  const them = sessions === 1 ? "it" : "them";
  return `${count} that got an issue ${sessions === 1 ? "is" : "are"} being added, ${limit.toLocaleString("en-US")} in each refresh; the page counts ${sessions === 1 ? "its" : "their"} work from the refresh that adds ${them}.`;
}

/** Whether the session spans describe `generation`: the checked reader refuses them otherwise. */
export function spansDescribe(db: Database, generation: string) {
  try {
    sessionSpans(db, generation);
    return true;
  } catch (error) {
    if (error instanceof StaleSessionSpansError) return false;
    throw error;
  }
}

function withPublishCache<T>(db: Database, publish: () => T): T {
  const resting = db.query<{ cache_size: number }, []>("PRAGMA main.cache_size").get();
  db.run(`PRAGMA main.cache_size = -${publishCacheKiB}`);
  try {
    return publish();
  } finally {
    if (resting) db.run(`PRAGMA main.cache_size = ${resting.cache_size}`);
  }
}

/**
 * Each in-memory model's schema after its migrations, serialized, one for each list of surface
 * migrations. A model opened at `:memory:` starts from a copy of it instead of applying every
 * migration again, which took about 30 ms a model; only tests open models in memory, about a
 * thousand in a run of the package's tests.
 */
const migratedMemory = new Map<string, Uint8Array>();

/**
 * Drops every kept copy, so the next model opened in memory applies its migrations, as the first
 * one of a process does. For tests whose check needs that first open.
 */
export function forgetMemoryImages(): void {
  migratedMemory.clear();
}

export function openModel(path: string, migrations: readonly Migration[] = []): Model {
  const memoryKey =
    path === ":memory:"
      ? JSON.stringify(migrations.map(({ id, sql, presentWhen }) => [id, sql, presentWhen ?? null]))
      : null;
  const image = memoryKey === null ? undefined : migratedMemory.get(memoryKey);
  const db = image
    ? Database.deserialize(image, { strict: true })
    : new Database(path, { create: true, strict: true });
  try {
    db.exec(
      `PRAGMA busy_timeout = ${busyTimeoutMs}; PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON;`
    );
    migrate(db, migrations);
    if (memoryKey !== null && image === undefined) migratedMemory.set(memoryKey, db.serialize());
    for (const [table, columns] of Object.entries(tables)) {
      const prefix =
        table === "interval_revisions"
          ? "certified INTEGER NOT NULL, refused INTEGER NOT NULL, "
          : "";
      db.run(`CREATE TEMP TABLE stage_${table} (${prefix}${columns}) STRICT`);
    }
    db.run(`CREATE TEMP TABLE stage_revision_keys (
      host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    db.run(`CREATE TEMP TABLE stage_link_keys (
      host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    db.run(`CREATE TEMP TABLE stage_cut_held (
      host TEXT NOT NULL, session_id TEXT NOT NULL, data_at INTEGER, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    db.run(`CREATE TEMP TABLE changed_sessions (
      host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    db.run(`CREATE TEMP TABLE stage_activity_boundary (
      host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    // Sessions this refresh keeps with their last data: the store showed no row of a committed batch
    // for them at the cut.
    db.run(`CREATE TEMP TABLE stage_held_sessions (
      host TEXT NOT NULL, session_id TEXT NOT NULL, first_held_at INTEGER NOT NULL,
      refreshes INTEGER NOT NULL, data_at INTEGER NOT NULL, reason TEXT NOT NULL,
      PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    db.run(`CREATE TEMP TABLE stage_session_rows (
      host TEXT NOT NULL, session_id TEXT NOT NULL, state TEXT NOT NULL,
      PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    // Sessions that are members in this refresh's reads and wait for a later refresh to be added,
    // and the rows of them this refresh read.
    db.run(`CREATE TEMP TABLE stage_waiting_members (
      host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    for (const table of waitingTables)
      db.run(`CREATE TEMP TABLE stage_waiting_${table} (${tables[table]}) STRICT`);
    db.run(`CREATE TEMP TABLE stage_changed_work (
      host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    db.run(`CREATE TEMP TABLE stage_retained_work (
      host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    db.run(`CREATE TEMP TABLE stage_failed_recovery (
      host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    db.run(stageWorkSumsSql);
    db.run(stageWorkHistorySql);
    prepareWorkComparison(db);
    db.run(stageSessionSpansSql);
    db.run(`CREATE TEMP TABLE stage_interval_sessions (
      host TEXT NOT NULL, session_id TEXT NOT NULL, revision TEXT
    ) STRICT`);
    db.run(
      "CREATE INDEX stage_interval_sessions_key ON stage_interval_sessions (host, session_id)"
    );
    db.run("CREATE INDEX stage_memberships_session ON stage_memberships (host, session_id)");
    db.run(
      "CREATE INDEX stage_experiment_sessions ON stage_experiment_memberships (host, session_id)"
    );
  } catch (error) {
    db.close();
    throw error;
  }
  const names = Object.keys(tables) as (keyof typeof tables)[];
  const reader = readModel(db);
  const writeFailure = db.query("UPDATE generation SET refresh_error = ? WHERE id IS ?");
  // The time of each publish's refresh, from its cut; only the most recent `recentRefreshes` stay.
  const recordRefreshTime = db.query("INSERT INTO refresh_times (took_ms) VALUES (?)");
  const keepRecentRefreshTimes = db.query(
    "DELETE FROM refresh_times WHERE id NOT IN (SELECT id FROM refresh_times ORDER BY id DESC LIMIT ?)"
  );
  const incrementalReady = db.query<{ ready: number }, []>(
    `SELECT transcript_coverage_ready = 1 AND work_sums_generation_id = id
      AND session_spans_generation_id = id AND membership_claims_generation_id = id AS ready
      FROM generation`
  );
  const hasCertifiedGeneration = () => incrementalReady.get()?.ready === 1;
  const workSumsReady = db.query<{ ready: number }, []>(
    "SELECT id IS NOT NULL AND work_sums_generation_id = id AS ready FROM generation"
  );
  // Coverage is replaced at publish; startup can stamp indexes without restoring source rows.
  const experimentCoverage = db.query(
    "SELECT 1 FROM coverage WHERE source = 'experiment membership' LIMIT 1"
  );
  // The last generation's span read succeeded: its span line has the success detail.
  const spanReadSucceeded = db.query<{ found: number }, [string, string]>(
    "SELECT 1 AS found FROM coverage WHERE source = ?1 AND detail = ?2 LIMIT 1"
  );
  const issueEventsReady = db.query<{ ready: number }, []>(
    "SELECT id IS NOT NULL AND issue_events_generation_id = id AS ready FROM generation"
  );
  // A parents row whose newest snapshot says the parent always has a known row, since that
  // snapshot is one that says it. A row without one was kept by an earlier build of this change,
  // which wrote no known rows, so the next refresh reads every issue again.
  const issueTreeReady = db.query<{ ready: number }, []>(
    `SELECT id IS NOT NULL AND issue_tree_generation_id = id AND issue_parents_generation_id = id
      AND NOT EXISTS (
        SELECT 1 FROM issue_parents
        WHERE (parent_known = 0 OR known_owner IS NULL) AND parent_known = 1
      ) AS ready FROM generation`
  );
  const revisionAnswersReady = db.query<{ ready: number }, []>(
    "SELECT id IS NOT NULL AND revision_answers_generation_id = id AS ready FROM generation"
  );
  const issueClaimsReady = db.query<{ ready: number }, []>(
    "SELECT id IS NOT NULL AND issue_claims_generation_id = id AS ready FROM generation"
  );
  const linkKeysReady = db.query<{ ready: number }, []>(
    `SELECT id IS NOT NULL AND link_rows_generation_id = id AND waiting_rows_generation_id = id
      AND issue_claims_generation_id = id AS ready FROM generation`
  );
  const experimentKeysReady = db.query<{ ready: number }, [string]>(
    `SELECT id IS NOT NULL AND experiment_keys_generation_id = id AND waiting_rows_generation_id = id
      AND experiment_cut_notes_generation_id = id AND experiment_definition = ?1 AS ready
      FROM generation`
  );
  const savedExperimentSource = db.query<{ same: number }, [string | null]>(
    `SELECT id IS NOT NULL AND waiting_rows_generation_id = id AND experiment_definition IS ?1 AS same
      FROM generation`
  );
  const replicaRecoveryReady = db.query<{ ready: number }, []>(
    "SELECT id IS NOT NULL AND replica_recovery_generation_id = id AS ready FROM generation"
  );
  const checkpoint =
    db.query(`UPDATE generation SET id = ?, start_at = ?, end_at = ?, observed_at = ?,
    published_at = ?, refresh_error = NULL, transcript_coverage_ready = 1,
    work_sums_generation_id = ?1, session_spans_generation_id = ?1,
    membership_claims_generation_id = ?1, issue_events_generation_id = ?1,
    revision_answers_generation_id = ?1, issue_claims_generation_id = ?1,
    experiment_keys_generation_id = ?1, waiting_rows_generation_id = ?1,
    experiment_cut_notes_generation_id = ?1,
    link_rows_generation_id = ?1, issue_tree_generation_id = ?1, issue_parents_generation_id = ?1,
    experiment_label_ties_generation_id = CASE WHEN NOT EXISTS (
      SELECT 1 FROM experiment_memberships e WHERE e.evidence = '["issue_label"]' AND NOT EXISTS (
        SELECT 1 FROM experiment_label_ties t
        WHERE (t.experiment_id, t.host, t.session_id) = (e.experiment_id, e.host, e.session_id)
      )
    ) THEN ?1 END,
    replica_proof_generation_id = NULL,
    replica_read_generation_id = CASE WHEN ?7 THEN ?1 END,
    replica_recovery_generation_id = CASE WHEN ?7 THEN ?1 END,
    experiment_definition = ?6, certified_generation_id = NULL`);
  const finishPublication = db.query(`UPDATE generation SET published_at = ?2,
    replica_proof_generation_id = CASE WHEN ?3 THEN '${replicaProofStampPrefix}' || ?1 END`);
  const changed = db.query("INSERT OR IGNORE INTO changed_sessions VALUES (?, ?)");
  const refreshActivityBoundary = db.query(`INSERT OR IGNORE INTO stage_activity_boundary
    SELECT a.host, a.session_id FROM activity a
    WHERE a.at >= ?1 AND a.at < ?2
    AND NOT EXISTS (SELECT 1 FROM changed_sessions c WHERE c.host = a.host AND c.session_id = a.session_id)
    AND NOT EXISTS (
      SELECT 1 FROM stage_held_sessions h WHERE h.host = a.host AND h.session_id = a.session_id
    )
    AND EXISTS (
      SELECT 1 FROM activity b WHERE b.host = a.host AND b.session_id = a.session_id
        AND b.at >= ?2 AND b.at < ?3
    )`);
  const activityBoundaryKeys = db.query<SessionKey, []>(
    "SELECT host, session_id AS sessionId FROM stage_activity_boundary ORDER BY host, session_id"
  );
  const readChanges = db.query<{ host: string; sessionId: string }, []>(
    `SELECT c.host, c.session_id AS sessionId FROM changed_sessions c
    WHERE EXISTS (SELECT 1 FROM stage_memberships m WHERE (m.host, m.session_id) = (c.host, c.session_id))
       OR EXISTS (SELECT 1 FROM stage_experiment_memberships e WHERE (e.host, e.session_id) = (c.host, c.session_id))
    ORDER BY c.host, c.session_id`
  );
  // The last generation's members in the new window that a membership row of this refresh lacks.
  // A member that only the span view names is never missing: it has no transcript rows to wait
  // for, so it leaves when no span read names it.
  const missingMembers = db.query<SessionKey, [number]>(`
    WITH missing AS (
      SELECT host, session_id FROM memberships m WHERE NOT EXISTS (
        SELECT 1 FROM stage_memberships s
        WHERE (s.issue_key, s.host, s.session_id) = (m.issue_key, m.host, m.session_id))
      UNION
      SELECT host, session_id FROM experiment_memberships e
      WHERE e.evidence <> '${spanMemberEvidence}' AND NOT EXISTS (
        SELECT 1 FROM stage_experiment_memberships s
        WHERE (s.experiment_id, s.host, s.session_id) = (e.experiment_id, e.host, e.session_id))
    )
    SELECT host, session_id AS sessionId FROM missing m
    WHERE EXISTS (SELECT 1 FROM session_spans s
      WHERE (s.host, s.session_id) = (m.host, m.session_id) AND s.to_at > ?1)
      OR EXISTS (SELECT 1 FROM activity a
        WHERE (a.host, a.session_id) = (m.host, m.session_id) AND a.at >= ?1)
    ORDER BY host, sessionId`);
  const heldBefore = db.query<
    { firstHeldAt: number; refreshes: number; dataAt: number },
    [string, string]
  >(`SELECT first_held_at AS firstHeldAt, refreshes, data_at AS dataAt FROM held_sessions
    WHERE host = ? AND session_id = ?`);
  const holdSession = db.query(
    "INSERT OR REPLACE INTO stage_held_sessions VALUES (?, ?, ?, ?, ?, ?)"
  );
  const heldKeys = "SELECT host, session_id FROM stage_held_sessions";
  const missingLinkedKeys =
    "SELECT host, session_id FROM stage_session_rows WHERE state GLOB 'linked_*'";
  const heldLinkedKeys = `${missingLinkedKeys} INTERSECT ${heldKeys}`;
  // A row-value NOT IN reads the whole list again for each row it does not find (`unlisted`).
  const notMissingLinked = (row: string) => `NOT EXISTS (
    SELECT 1 FROM stage_session_rows s
    WHERE s.host = ${row}.host AND s.session_id = ${row}.session_id AND s.state GLOB 'linked_*'
  )`;
  const keepHeldMemberships = (previousGeneration: string) => {
    db.run(`INSERT INTO stage_membership_claims (${tableColumns.membership_claims})
      SELECT ${tableColumns.membership_claims} FROM membership_claims c
      WHERE (c.host, c.session_id) IN (${heldKeys}) AND NOT EXISTS (
        SELECT 1 FROM stage_memberships s
        WHERE (s.issue_key, s.host, s.session_id) = (c.issue_key, c.host, c.session_id))`);
    db.run(`INSERT OR IGNORE INTO stage_memberships (${tableColumns.memberships})
      SELECT ${tableColumns.memberships} FROM memberships WHERE (host, session_id) IN (${heldKeys})`);
    db.run(`INSERT INTO stage_experiment_label_ties (${tableColumns.experiment_label_ties})
      SELECT ${tableColumns.experiment_label_ties} FROM experiment_label_ties t
      WHERE (t.host, t.session_id) IN (${heldKeys}) AND NOT EXISTS (
        SELECT 1 FROM stage_experiment_memberships s
        WHERE (s.experiment_id, s.host, s.session_id) = (t.experiment_id, t.host, t.session_id))`);
    db.run(`INSERT OR IGNORE INTO stage_experiment_memberships (${tableColumns.experiment_memberships})
      SELECT ${tableColumns.experiment_memberships} FROM experiment_memberships
      WHERE (host, session_id) IN (${heldKeys})`);
    if (spansDescribe(db, previousGeneration))
      db.run(`INSERT OR IGNORE INTO stage_session_spans
        SELECT s.host, s.session_id, s.from_at, s.to_at FROM ${sessionSpans(db, previousGeneration)} s
        JOIN stage_held_sessions h USING (host, session_id)
        WHERE h.reason <> 'loading' OR EXISTS (
          SELECT 1 FROM stage_session_rows n WHERE (n.host, n.session_id) = (s.host, s.session_id)
          AND n.state = 'linked_loading'
        )`);
  };
  // A held session keeps all its rows: it is not a changed session of this refresh.
  const releaseHeldChanges = () => {
    db.run(`DELETE FROM changed_sessions WHERE (host, session_id) IN (${heldKeys})`);
    db.run(`DELETE FROM stage_changed_work WHERE (host, session_id) IN (${heldKeys})`);
  };
  const heldByHost = db.query<
    { host: string; reason: HeldReason; sessions: number; dataAt: number },
    []
  >(`SELECT host, reason, count(*) AS sessions, min(data_at) AS dataAt FROM stage_held_sessions
    GROUP BY host, reason ORDER BY reason, host`);
  const noteSessionRow = db.query(`INSERT INTO stage_session_rows VALUES (?1, ?2, ?3)
    ON CONFLICT (host, session_id) DO UPDATE SET state = CASE
      WHEN excluded.state GLOB 'linked_*' THEN excluded.state
      WHEN stage_session_rows.state GLOB 'linked_*' THEN stage_session_rows.state
      WHEN excluded.state IN ('replaced', 'rowless') THEN excluded.state
      WHEN stage_session_rows.state = 'approximate_membership' AND excluded.state = 'approximate'
        THEN 'approximate_both'
      ELSE stage_session_rows.state END`);
  const noteExperimentCandidate = db.query(
    "INSERT OR REPLACE INTO stage_experiment_cut_notes VALUES (?, ?, ?)"
  );
  const sessionRowsByHost = db.query<
    { host: string; state: Parameters<typeof sessionRowsDetail>[0]; sessions: string },
    []
  >(
    `SELECT host, state, json_group_array(session_id) AS sessions FROM (
      SELECT host, state, session_id FROM stage_session_rows r
      WHERE NOT EXISTS (
        SELECT 1 FROM stage_held_sessions h WHERE h.host = r.host AND h.session_id = r.session_id
      )
      ORDER BY host, state, session_id
    ) GROUP BY host, state ORDER BY state, host`
  );
  const cutHeld = db.query(`INSERT OR IGNORE INTO stage_cut_held
    SELECT ?1, ?2, CASE
      WHEN ?3 IS NULL OR NOT EXISTS (
        SELECT 1 FROM activity WHERE host = ?1 AND session_id = ?2 AND at >= ?4 AND at < ?5
      ) THEN NULL
      WHEN EXISTS (SELECT 1 FROM cut_held_sessions WHERE host = ?1 AND session_id = ?2)
        THEN (SELECT data_at FROM cut_held_sessions WHERE host = ?1 AND session_id = ?2)
      ELSE ?3 END`);
  const dropCutHeldPoints = db.query(`DELETE FROM stage_activity
    WHERE (host, session_id) IN (SELECT host, session_id FROM stage_cut_held)`);
  const keepCutHeldPoints = db.query(`INSERT INTO stage_activity (${tableColumns.activity})
    SELECT ${tableColumns.activity} FROM activity
    WHERE (host, session_id) IN (SELECT host, session_id FROM stage_cut_held) AND at >= ? AND at < ?`);
  const holdCutRefused = (
    keys: readonly SessionKey[],
    previous: Generation | null,
    from: number,
    to: number
  ) =>
    stageEach([null], () => {
      for (const { host, sessionId } of keys)
        cutHeld.run(host, sessionId, previous?.observedAt ?? null, from, to);
      dropCutHeldPoints.run();
      if (previous) keepCutHeldPoints.run(from, to);
    });
  const cutHeldByHost = db.query<
    { host: string; sessions: number; dataAt: number | null },
    []
  >(`SELECT host, count(*) AS sessions, min(data_at) AS dataAt FROM stage_cut_held
    GROUP BY host, data_at IS NULL ORDER BY host, data_at IS NULL`);
  // The sessions that are members in this refresh's reads and were no members of the last
  // generation, after the first `?2` of them by their newest work: an open link counts as working
  // at the observation `?1`, then the latest end, then the latest start.
  const waitNewMembers = db.query(`WITH previous_members AS (
      SELECT host, session_id FROM memberships
      UNION SELECT host, session_id FROM experiment_memberships
    )
    INSERT INTO stage_waiting_members
    SELECT m.host, m.session_id FROM (
      SELECT host, session_id, started_at, ended_at FROM stage_memberships
      UNION ALL SELECT host, session_id, started_at, ended_at FROM stage_experiment_memberships
    ) m LEFT JOIN previous_members p USING (host, session_id)
    WHERE p.host IS NULL
    GROUP BY m.host, m.session_id
    ORDER BY max(coalesce(m.ended_at, ?1)) DESC, max(m.started_at) DESC, m.host, m.session_id
    LIMIT -1 OFFSET ?2`);
  const waitingKeys = "SELECT host, session_id FROM stage_waiting_members";
  const waitingCount = db.query<{ n: number }, []>(
    "SELECT count(*) AS n FROM stage_waiting_members"
  );
  const experimentKeys = db.query<{ host: string; sessionId: string }, []>(
    "SELECT DISTINCT host, session_id AS sessionId FROM stage_experiment_memberships"
  );
  const experimentRereads = `SELECT host, session_id FROM changed_sessions
    UNION SELECT host, session_id FROM held_sessions
    UNION SELECT host, session_id FROM session_cut_notes
      WHERE state = 'unknown' AND reason NOT GLOB 'linked_*'
    UNION SELECT host, session_id FROM experiment_cut_notes`;
  const rereadExperiments = db.query<SessionKey, []>(
    `SELECT host, session_id AS sessionId FROM (${experimentRereads}) ORDER BY host, sessionId`
  );
  // A label's rows come whole from every read (the label read takes no session keys), so a refresh
  // that reads only changed members keeps no label row: a label added to or dropped from an issue
  // changes no session.
  const keepExperiments = db.query(`INSERT INTO stage_experiment_memberships
    (${tableColumns.experiment_memberships}) SELECT ${tableColumns.experiment_memberships} FROM (
      SELECT ${tableColumns.experiment_memberships} FROM experiment_memberships
      UNION ALL SELECT ${tableColumns.experiment_memberships} FROM waiting_experiment_memberships
    ) k WHERE started_at < ?2 AND coalesce(ended_at, started_at) >= ?1
      AND evidence <> '["issue_label"]'
      AND NOT EXISTS (SELECT 1 FROM (${experimentRereads}) c
        WHERE (c.host, c.session_id) = (k.host, k.session_id))`);
  const keptLinks = `SELECT issue_key, host, session_id, started_at, ended_at, 0 AS unreadable
      FROM memberships
    UNION ALL SELECT issue_key, host, session_id, started_at, ended_at, 0 FROM waiting_memberships
    UNION ALL SELECT issue_key, host, session_id, started_at, ended_at, unreadable FROM rejected_links`;
  const linkIn = `((k.started_at < ?2 AND (k.ended_at IS NULL OR k.ended_at > ?1))
    OR coalesce(e.transcript_to > ?1, 0))`;
  const linkOut = `((k.started_at >= ?2 OR coalesce(k.ended_at < ?1, 0)) AND e.host IS NOT NULL
    AND (e.transcript_to IS NULL OR e.transcript_to < ?1))`;
  const notLinkKey = `NOT EXISTS (SELECT 1 FROM stage_link_keys x
    WHERE x.host = k.host AND x.session_id = k.session_id)`;
  const pickLinkKeys = db.query(`INSERT OR IGNORE INTO stage_link_keys
    SELECT host, session_id FROM changed_sessions
    UNION SELECT host, session_id FROM held_sessions
    UNION SELECT host, session_id FROM session_cut_notes WHERE reason GLOB 'linked_*'
    UNION SELECT k.host, k.session_id FROM (${keptLinks}) k
      LEFT JOIN transcript_ends e ON (e.host, e.session_id) = (k.host, k.session_id)
      WHERE k.unreadable = 1 OR k.started_at IS NULL OR NOT (${linkIn} OR ${linkOut})
        OR (k.issue_key, k.session_id) IN (SELECT issue_key, session_id FROM (
          SELECT ${tableColumns.issue_claims} FROM stage_issue_claims
          EXCEPT SELECT ${tableColumns.issue_claims} FROM issue_claims))`);
  const linkKeys = db.query<SessionKey, []>(
    "SELECT host, session_id AS sessionId FROM stage_link_keys ORDER BY host, sessionId"
  );
  const keepLinks = (from: number, to: number) => {
    const memberColumns = tableColumns.memberships
      .split(", ")
      .map((column) => `k.${column}`)
      .join(", ");
    db.query(`INSERT INTO stage_memberships (${tableColumns.memberships}) SELECT ${memberColumns}
      FROM (SELECT ${tableColumns.memberships} FROM memberships
        UNION ALL SELECT ${tableColumns.memberships} FROM waiting_memberships) k
      LEFT JOIN transcript_ends e ON (e.host, e.session_id) = (k.host, k.session_id)
      WHERE ${notLinkKey} AND ${linkIn}`).run(from, to);
    db.run(`INSERT INTO stage_membership_claims (${tableColumns.membership_claims})
      SELECT ${tableColumns.membership_claims} FROM (
        SELECT ${tableColumns.membership_claims} FROM membership_claims
        UNION ALL SELECT ${tableColumns.membership_claims} FROM waiting_membership_claims
      ) WHERE (issue_key, host, session_id) IN (SELECT issue_key, host, session_id FROM stage_memberships)`);
    const rejectedColumns = tableColumns.rejected_links
      .split(", ")
      .map((column) => `k.${column}`)
      .join(", ");
    db.query(`INSERT INTO stage_rejected_links (${tableColumns.rejected_links})
      SELECT ${rejectedColumns} FROM rejected_links k
      LEFT JOIN transcript_ends e ON (e.host, e.session_id) = (k.host, k.session_id)
      WHERE ${notLinkKey} AND k.unreadable = 0 AND k.started_at IS NOT NULL AND ${linkIn}`).run(
      from,
      to
    );
    db.run(`INSERT INTO stage_transcript_ends (${tableColumns.transcript_ends})
      SELECT ${tableColumns.transcript_ends} FROM transcript_ends k WHERE ${notLinkKey}
        AND (host, session_id) IN (SELECT host, session_id FROM stage_memberships
          UNION SELECT host, session_id FROM stage_rejected_links)`);
  };
  const rejectedLink = db.query("INSERT INTO stage_rejected_links VALUES (?, ?, ?, ?, ?, ?, ?, ?)");
  const transcriptEnd = db.query("INSERT OR REPLACE INTO stage_transcript_ends VALUES (?, ?, ?)");
  const linkCounts = db.query<Omit<LinkCoverage, "hosts">, []>(
    `SELECT coalesce(sum(invalid_key), 0) AS invalidKey, coalesce(sum(no_host), 0) AS noHost,
      coalesce(sum(unreadable), 0) AS unreadable FROM stage_rejected_links`
  );
  const linkHosts = db.query<{ host: string }, []>(
    `SELECT host FROM stage_memberships WHERE host != ''
      UNION SELECT host FROM stage_rejected_links WHERE host != '' ORDER BY host`
  );
  const memberSessions = `SELECT host, session_id FROM stage_memberships
    UNION SELECT host, session_id FROM stage_experiment_memberships`;
  const allSessionKeys = db.query<{ host: string; sessionId: string }, []>(`
    SELECT host, session_id AS sessionId FROM (${memberSessions}) ORDER BY host, sessionId
  `);
  const recoveryEnd = db.query<{ endAt: number }, [string, string]>(`
    SELECT coalesce(
      (SELECT to_at FROM session_spans WHERE host = ?1 AND session_id = ?2
        AND EXISTS (SELECT 1 FROM generation WHERE id = session_spans_generation_id)),
      (SELECT max(end_at) FROM (
        SELECT max(coalesce(ended_at, started_at)) AS end_at FROM stage_memberships
          WHERE host = ?1 AND session_id = ?2
        UNION ALL
        SELECT max(coalesce(ended_at, started_at)) AS end_at FROM stage_experiment_memberships
          WHERE host = ?1 AND session_id = ?2
      )),
      0
    ) AS endAt`);
  const recheckWork = db.query(`INSERT OR IGNORE INTO changed_sessions
    SELECT m.host, m.session_id FROM (${memberSessions}) m
    LEFT JOIN stage_interval_revisions r USING (host, session_id)
    LEFT JOIN session_work_coverage w USING (host, session_id)
    LEFT JOIN uncounted_work u USING (host, session_id)
    WHERE NOT EXISTS (
      SELECT 1 FROM stage_session_work_coverage c WHERE (c.host, c.session_id) = (m.host, m.session_id)
    ) AND ((r.certified = 1 AND u.cause IN ('waiting', 'refused', 'recovery_unavailable'))
      OR (?1 AND (r.certified IS NOT 1 OR w.complete_through IS NULL OR w.complete_through < (
        SELECT max(c.through) FROM coverage c WHERE c.source = 'transcripts' AND c.host = m.host
      ))))`);
  const workGenerationMatches =
    "g.work_sums_generation_id = g.id AND g.session_spans_generation_id = g.id";
  const workCandidates = (filter: string) => `WITH ${currentWorkHistory}
    SELECT m.host, m.session_id AS sessionId, r.revision,
      CASE WHEN w.host IS NOT NULL THEN old.revision END AS savedRevision,
      w.complete_through AS savedThrough, c.through AS transcriptThrough,
      coalesce(h.from_at, g.start_at) AS savedFrom, coalesce(h.to_at, g.end_at) AS savedTo,
      coalesce(h.measuring_again, 0) AS measuringAgain,
      coalesce(u.cause = 'recovery_unavailable', 0) AS recoveryUnavailable
    FROM (${memberSessions}) m CROSS JOIN generation g
    LEFT JOIN session_work_coverage w ON (w.host, w.session_id) = (m.host, m.session_id)
      AND ${workGenerationMatches}
    LEFT JOIN interval_revisions old ON (old.host, old.session_id) = (m.host, m.session_id)
    LEFT JOIN current_work_history h ON (h.host, h.session_id) = (w.host, w.session_id)
    LEFT JOIN stage_interval_revisions r ON (r.host, r.session_id) = (m.host, m.session_id)
    LEFT JOIN changed_sessions d ON (d.host, d.session_id) = (m.host, m.session_id)
    LEFT JOIN uncounted_work u ON (u.host, u.session_id) = (m.host, m.session_id)
    LEFT JOIN stage_coverage c ON c.source = 'transcripts' AND c.host = m.host
    WHERE (${filter}) AND ${notMissingLinked("m")}
    ORDER BY m.host, m.session_id`;
  type WorkCandidate = SessionKey & {
    revision: string | null;
    savedRevision: string | null;
    savedThrough: number | null;
    transcriptThrough: number | null;
    recoveryUnavailable: number;
    savedFrom: number | null;
    savedTo: number | null;
    measuringAgain: number;
  };
  const pendingWork = db.query<WorkCandidate, []>(
    workCandidates(
      "r.certified IS NOT 1 AND (r.revision IS NOT NULL OR w.complete_through IS NOT NULL)"
    )
  );
  const freshWork = db.query<WorkCandidate, [number, number, number]>(
    workCandidates(`r.certified = 1 AND c.through IS NOT NULL AND (
      ?1 = 0 OR d.host IS NOT NULL OR r.revision IS NOT old.revision
      OR u.cause IN ('waiting', 'refused', 'recovery_unavailable')
      OR h.measuring_again = 1
      OR (min(c.through, ?2) > min(?3, w.complete_through)
        AND (w.complete_through > ?3 OR w.complete_through < (
          SELECT max(p.through) FROM coverage p WHERE p.source = 'transcripts' AND p.host = m.host
        )))
    )`)
  );
  const retryCertificates = db.query<SessionKey & { revision: string; savedRevision: string }, []>(`
    SELECT r.host, r.session_id AS sessionId, r.revision, old.revision AS savedRevision
    FROM uncounted_work u
    JOIN stage_interval_revisions r USING (host, session_id)
    JOIN interval_revisions old USING (host, session_id)
    JOIN session_work_coverage w USING (host, session_id)
    WHERE u.cause = 'recovery_unavailable' AND r.certified = 1 AND r.revision <> old.revision
      AND EXISTS (SELECT 1 FROM generation WHERE uncounted_work_generation_id IS id)
      AND (
        EXISTS (SELECT 1 FROM stage_memberships m WHERE (m.host, m.session_id) = (r.host, r.session_id))
        OR EXISTS (SELECT 1 FROM stage_experiment_memberships e WHERE (e.host, e.session_id) = (r.host, r.session_id))
      )`);
  const changeWork = db.query("INSERT OR IGNORE INTO stage_changed_work VALUES (?, ?)");
  const failRecovery = db.query("INSERT OR IGNORE INTO stage_failed_recovery VALUES (?, ?)");
  const retainedWork = db.query("INSERT OR IGNORE INTO stage_retained_work VALUES (?, ?)");
  const changedRetainedWork = db.query<SessionKey, []>(`
    SELECT host, session_id AS sessionId FROM stage_retained_work
    WHERE (host, session_id) IN (
      SELECT host, session_id FROM changed_sessions UNION SELECT host, session_id FROM stage_changed_work
    )`);
  const spanRefreshKeys = db.query<SessionKey, []>(`
    SELECT host, session_id AS sessionId FROM (${memberSessions})
    WHERE (host, session_id) IN (
      SELECT host, session_id FROM changed_sessions UNION SELECT host, session_id FROM stage_changed_work
    ) ORDER BY host, sessionId`);
  const savedWorkExtent = createSavedWorkExtent(db);
  const recoverableSessions = db.query<
    { host: string; sessionId: string; revision: string | null },
    [number]
  >(`SELECT m.host, m.session_id AS sessionId, r.revision
    FROM (${memberSessions}) m LEFT JOIN stage_interval_revisions r USING (host, session_id)
    WHERE (?1 = 0 OR EXISTS (
      SELECT 1 FROM changed_sessions d WHERE d.host = m.host AND d.session_id = m.session_id
    )) AND ${notMissingLinked("m")}
    AND NOT EXISTS (
      SELECT 1 FROM stage_session_work_coverage c WHERE c.host = m.host AND c.session_id = m.session_id
    )
    ORDER BY m.host, m.session_id`);
  const issue = db.query("INSERT INTO stage_issues VALUES (?, ?, ?, ?)");
  const issueOrder = db.query("INSERT INTO stage_issue_events VALUES (?, ?, ?)");
  const keptIssue = db.query<
    {
      project: string;
      title: string | null;
      status: string | null;
      newest: string;
      snapshot: string | null;
    },
    [string]
  >(`SELECT i.project, i.title, i.status, e.newest_event AS newest, e.snapshot_event AS snapshot
    FROM issue_events e JOIN issues i USING (issue_key) WHERE e.issue_key = ?`);
  // For each issue a snapshot names, the newest such snapshot and the issue's parent by it, and
  // the newest snapshot that says that parent (`issue_parents`), which `stageIssueTree` walks. A
  // snapshot replaces the staged one of its kind for an issue when it is newer by its event and
  // then its owner's key, or ties with it: the same snapshot read again, or, from a source with no
  // event order, a later-read snapshot of the same issue.
  const parentRecord = db.query<unknown, [string, string | null, number, string | null, string]>(
    `INSERT INTO stage_issue_parents (issue_key, parent, parent_known, event, owner)
    VALUES (?1, ?2, ?3, ?4, ?5)
    ON CONFLICT (issue_key) DO UPDATE SET parent = excluded.parent,
      parent_known = excluded.parent_known, event = excluded.event, owner = excluded.owner
    WHERE (coalesce(excluded.event, ''), excluded.owner) >= (coalesce(event, ''), owner)`
  );
  const knownParentRecord = db.query<unknown, [string, string | null, string | null, string]>(
    `UPDATE stage_issue_parents SET known_parent = ?2, known_event = ?3, known_owner = ?4
    WHERE issue_key = ?1 AND (
      known_owner IS NULL OR (coalesce(?3, ''), ?4) >= (coalesce(known_event, ''), known_owner)
    )`
  );
  const parentRecords = (
    key: string,
    newest: { parent: string | null; known: boolean; event: string | null; owner: string },
    known: { parent: string | null; event: string | null; owner: string } | null
  ) => {
    parentRecord.run(key, newest.parent, newest.known ? 1 : 0, newest.event, newest.owner);
    if (known) knownParentRecord.run(key, known.parent, known.event, known.owner);
  };
  const keepParents = db.query(`INSERT INTO stage_issue_parents
    SELECT ${tableColumns.issue_parents} FROM issue_parents`);
  // The parent by one snapshot of each issue it names: its own issue first, then its chain,
  // nearest first. An issue named twice, as on a loop of parents, has its parent at its first
  // place. A chain of `dispatchAncestorCap` ancestors can stop before a top-level issue, so the
  // parent of its last issue is unknown.
  const snapshotParents = (owner: string, chain: readonly string[], event: string | null) => {
    const named = [owner, ...chain];
    const stops = chain.length >= dispatchAncestorCap;
    const seen = new Set<string>();
    for (const [index, key] of named.entries()) {
      if (seen.has(key)) continue;
      seen.add(key);
      const unknown = stops && index === named.length - 1;
      const parent = unknown ? null : (named[index + 1] ?? null);
      parentRecords(
        key,
        { parent, known: !unknown, event, owner },
        unknown ? null : { parent, event, owner }
      );
    }
  };
  const keptParent = db.query<{ parent: string | null; parent_known: number }, [string]>(
    "SELECT parent, parent_known FROM issue_tree_nodes WHERE issue_key = ?"
  );
  const notRead = "issue_key NOT IN (SELECT issue_key FROM stage_issues)";
  const keptWithoutSnapshot = db.query<{ n: number }, []>(
    `SELECT count(*) AS n FROM issue_events WHERE snapshot_event IS NULL AND ${notRead}`
  );
  const keepIssues = () => {
    db.run(`INSERT OR IGNORE INTO stage_issue_tree_nodes SELECT ${tableColumns.issue_tree_nodes}
      FROM issue_tree_nodes n JOIN issue_events e USING (issue_key) WHERE n.${notRead}`);
    db.run(`INSERT INTO stage_issue_events SELECT ${tableColumns.issue_events} FROM issue_events
      WHERE ${notRead}`);
    db.run(`INSERT INTO stage_issues SELECT i.issue_key, i.project, i.title, i.status
      FROM issues i JOIN issue_events e USING (issue_key) WHERE i.${notRead}`);
  };
  const visibleProject = db.query("INSERT INTO stage_visible_projects VALUES (?, ?)");
  const keptVisibleProjects = db.query<VisibleProject, []>(
    "SELECT project, issue_key AS issueKey FROM visible_projects ORDER BY project"
  );
  const keptIssueProjects = db.query<{ project: string }, []>(
    "SELECT DISTINCT i.project FROM issues i JOIN issue_events e USING (issue_key)"
  );
  const missingIssueKeys = db.query<{ issue_key: string }, []>(`
    SELECT issue_key FROM stage_memberships
    UNION SELECT issue_key FROM stage_markers
    EXCEPT SELECT issue_key FROM stage_issues`);
  const treeNode = db.query(
    "INSERT OR REPLACE INTO stage_issue_tree_nodes VALUES (?, ?, ?, ?, ?, ?)"
  );
  const membership = db.query("INSERT INTO stage_memberships VALUES (?, ?, ?, ?, ?, ?, ?, ?)");
  const claimPeriod = db.query("INSERT INTO stage_membership_claims VALUES (?, ?, ?, ?, ?)");
  const claimTime = db.query("INSERT OR IGNORE INTO stage_issue_claims VALUES (?, ?, ?)");
  const keepClaims = db.query(`INSERT OR IGNORE INTO stage_issue_claims
    SELECT ${tableColumns.issue_claims} FROM issue_claims`);
  const claimedIn = db.query<{ found: number }, [string, string, number, number | null]>(
    `SELECT 1 AS found FROM stage_issue_claims WHERE issue_key = ?1 AND session_id = ?2
      AND at >= ?3 AND (?4 IS NULL OR at < ?4) LIMIT 1`
  );
  const putExperiment = db.query(
    "INSERT INTO stage_experiment_memberships VALUES (?, ?, ?, ?, ?, ?, ?, ?)"
  );
  const putLabelTie = db.query(
    `INSERT INTO stage_experiment_label_ties (${tableColumns.experiment_label_ties})
      VALUES (?, ?, ?, ?, ?, ?, ?)`
  );
  // A member that only the span view names never joins a session that another rule names, except a
  // project's label: a label is its own experiment, whose rows name the same session as a pod's,
  // so the order the two are staged in does not decide whether the span member is kept.
  const putSpanExperiment = db.query(`INSERT INTO stage_experiment_memberships
    SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8 WHERE NOT EXISTS (
      SELECT 1 FROM stage_experiment_memberships
      WHERE host = ?2 AND session_id = ?3 AND evidence NOT IN (?8, '["issue_label"]'))
    ON CONFLICT (experiment_id, host, session_id) DO UPDATE SET
      started_at = min(started_at, excluded.started_at),
      ended_at = max(ended_at, excluded.ended_at)`);
  // A member that only the span view names has no transcript span, activity or intervals, so the
  // first to the last instant of its calls is its observed span; without one no count holds it.
  // A session that also has another span keeps the widest of them.
  const observeSpanMembers = db.query(`INSERT INTO stage_session_spans
    SELECT host, session_id, min(started_at),
      max(max(started_at, coalesce(ended_at, started_at))) + 1
    FROM stage_experiment_memberships WHERE evidence = '${spanMemberEvidence}'
    GROUP BY host, session_id
    ON CONFLICT (host, session_id) DO UPDATE SET
      from_at = min(from_at, excluded.from_at), to_at = max(to_at, excluded.to_at)`);
  const activity = db.query("INSERT INTO stage_activity VALUES (?, ?, ?, ?)");
  const intervalRevision = db.query("INSERT INTO stage_interval_sessions VALUES (?, ?, ?)");
  const revision = db.query(`INSERT INTO stage_interval_revisions VALUES (?, ?, ?, ?, ?)
    ON CONFLICT(host, session_id) DO UPDATE SET revision = excluded.revision,
      certified = excluded.certified, refused = excluded.refused`);
  // A session whose revision the store did not answer keeps its last one, as a pending certificate.
  const keepLastRevision = db.query(`INSERT OR IGNORE INTO stage_interval_revisions
    SELECT 0, 0, host, session_id, revision FROM interval_revisions WHERE host = ? AND session_id = ?`);
  const revisionAnswer = db.query(`INSERT INTO stage_revision_answers VALUES (?, ?, ?, ?, ?)
    ON CONFLICT(host, session_id) DO UPDATE SET revision = excluded.revision,
      certified = excluded.certified, refused = excluded.refused`);
  const forgetRevisionAnswer = db.query(
    "DELETE FROM stage_revision_answers WHERE host = ? AND session_id = ?"
  );
  const lastRevisionRun = db.query<{ revision: string }, []>(
    "SELECT revision FROM revision_answers ORDER BY length(revision) DESC, revision DESC LIMIT 1"
  );
  const keptRevision = db.query<{ revision: string }, [string, string]>(
    "SELECT revision FROM revision_answers WHERE host = ? AND session_id = ?"
  );
  const revisionKey = db.query("INSERT OR IGNORE INTO stage_revision_keys VALUES (?, ?)");
  const pickRevisionKeys = () => {
    db.run(`INSERT OR IGNORE INTO stage_revision_keys SELECT m.host, m.session_id FROM (${memberSessions}) m
      WHERE EXISTS (SELECT 1 FROM changed_sessions c WHERE c.host = m.host AND c.session_id = m.session_id)
        OR NOT EXISTS (SELECT 1 FROM revision_answers a WHERE a.host = m.host AND a.session_id = m.session_id)`);
    db.run(`DELETE FROM stage_revision_keys AS k
      WHERE NOT EXISTS (SELECT 1 FROM stage_memberships m WHERE m.host = k.host AND m.session_id = k.session_id)
        AND NOT EXISTS (SELECT 1 FROM stage_experiment_memberships e WHERE e.host = k.host AND e.session_id = k.session_id)`);
  };
  const revisionKeys = db.query<SessionKey, []>(
    "SELECT host, session_id AS sessionId FROM stage_revision_keys ORDER BY host, sessionId"
  );
  const keepRevisionAnswers = () => {
    const kept = `FROM revision_answers a
      WHERE (EXISTS (SELECT 1 FROM stage_memberships m WHERE m.host = a.host AND m.session_id = a.session_id)
        OR EXISTS (SELECT 1 FROM stage_experiment_memberships e WHERE e.host = a.host AND e.session_id = a.session_id))
        AND NOT EXISTS (SELECT 1 FROM stage_revision_keys k WHERE k.host = a.host AND k.session_id = a.session_id)`;
    db.run(`INSERT INTO stage_revision_answers SELECT ${tableColumns.revision_answers} ${kept}`);
    db.run(`INSERT INTO stage_interval_revisions
      SELECT certified, refused, host, session_id, revision ${kept}`);
  };
  const certifiable = db.query<{ certified: number; revision: string }, [string, string]>(
    "SELECT certified, revision FROM stage_interval_revisions WHERE host = ? AND session_id = ?"
  );
  const certifySessions = db.query(`INSERT INTO stage_session_work_coverage
    SELECT r.host, r.session_id, max(c.through) FROM stage_interval_revisions r
    JOIN stage_coverage c ON c.host = r.host AND c.source = 'transcripts' AND c.through IS NOT NULL
    WHERE r.certified = 1
      AND NOT EXISTS (
        SELECT 1 FROM stage_retained_work w WHERE w.host = r.host AND w.session_id = r.session_id
      )
      AND NOT EXISTS (
        SELECT 1 FROM generation g CROSS JOIN session_work_coverage saved
        WHERE ${workGenerationMatches} AND (saved.host, saved.session_id) = (r.host, r.session_id)
          AND saved.complete_through > c.through
      )
      AND NOT EXISTS (
      SELECT 1 FROM stage_interval_sessions i WHERE i.host = r.host AND i.session_id = r.session_id
        AND i.revision IS NOT r.revision
    ) AND (
      EXISTS (SELECT 1 FROM stage_interval_sessions i WHERE i.host = r.host AND i.session_id = r.session_id)
      OR (?1 AND NOT EXISTS (
        SELECT 1 FROM changed_sessions d WHERE d.host = r.host AND d.session_id = r.session_id
      ) AND NOT EXISTS (
        SELECT 1 FROM stage_changed_work d WHERE d.host = r.host AND d.session_id = r.session_id
      ) AND EXISTS (
        SELECT 1 FROM session_work_coverage c WHERE c.host = r.host AND c.session_id = r.session_id
      ))
    ) GROUP BY r.host, r.session_id`);
  const recoveredCoverage = db.query("INSERT INTO stage_session_work_coverage VALUES (?, ?, ?)");
  const stagedWorkCoverage = db.query(
    "SELECT 1 FROM stage_session_work_coverage WHERE host = ? AND session_id = ?"
  );
  const clearStagedWork = db.query(
    "DELETE FROM stage_work_hours WHERE host = ? AND session_id = ?"
  );
  const countedSessions = db.query<{ host: string; sessionId: string }, []>(
    "SELECT host, session_id AS sessionId FROM stage_session_work_coverage"
  );
  const priorProof = db.query<
    {
      savedRevision: string | null;
      savedThrough: number;
      savedFrom: number;
      savedTo: number;
      measuringAgain: number;
      recoveryUnavailable: number;
    },
    [string, string]
  >(
    `WITH ${currentWorkHistory}
    SELECT CASE WHEN h.host IS NULL THEN r.revision ELSE h.revision END AS savedRevision,
      w.complete_through AS savedThrough, coalesce(h.from_at, g.start_at) AS savedFrom,
      coalesce(h.to_at, g.end_at) AS savedTo, coalesce(h.measuring_again, 0) AS measuringAgain,
      coalesce(u.cause = 'recovery_unavailable' AND g.uncounted_work_generation_id IS g.id, 0) AS recoveryUnavailable
    FROM generation g CROSS JOIN session_work_coverage w
    LEFT JOIN current_work_history h USING (host, session_id)
    LEFT JOIN interval_revisions r USING (host, session_id)
    LEFT JOIN uncounted_work u USING (host, session_id)
    WHERE w.host = ? AND w.session_id = ? AND ${workGenerationMatches}`
  );
  const recordRecoveredWork = db.query(`
    INSERT INTO stage_session_work_history
    SELECT 'recovered', ?1, ?2, ?3, ?4, ?5, ?6, r.revision
    FROM (SELECT 1) LEFT JOIN stage_interval_revisions r ON (r.host, r.session_id) = (?1, ?2)`);
  const priorRevisionReads = db.query<PriorIntervalRevision, [number, number]>(`
    SELECT h.host, h.session_id AS sessionId, h.revision
    FROM stage_session_work_history h JOIN session_work_coverage w USING (host, session_id)
    CROSS JOIN generation g
    LEFT JOIN uncounted_work u USING (host, session_id)
    WHERE h.disposition <> 'recovered' AND h.revision IS NOT NULL AND ?1 < w.complete_through
      AND (
        ?1 < min(g.start_at, h.from_at)
        OR min(?2, w.complete_through) > max(g.end_at, h.to_at)
        OR (g.uncounted_work_generation_id IS g.id AND u.cause = 'recovery_unavailable'
          AND (?1 < h.from_at OR min(?2, w.complete_through) > h.to_at))
      )
      AND ${notMissingLinked("h")}
      AND NOT EXISTS (
        SELECT 1 FROM stage_previous_work_spans p WHERE (p.host, p.session_id) = (h.host, h.session_id)
      )
    ORDER BY h.host, h.session_id`);
  const recordPriorSpan = db.query("INSERT INTO stage_previous_work_spans VALUES (?, ?, ?, ?)");
  const savedTranscriptSpan = db.query<{ from: number; last: number }, [string, string]>(`
    SELECT from_at AS "from", to_at - 1 AS last FROM session_spans
    WHERE host = ? AND session_id = ?
      AND EXISTS (SELECT 1 FROM generation WHERE session_spans_generation_id = id)`);
  const replacementCandidates = db.query<
    WorkReplacementCandidate & { since: number },
    [number | null, number, number]
  >(`
    WITH candidates AS (
      SELECT h.host, h.session_id AS sessionId,
        CASE WHEN h.disposition = 'recovered' THEN fresh.complete_through + 1 ELSE ?1 END AS since,
        min(coalesce(fresh.complete_through, w.complete_through),
          coalesce(p.to_at, s.to_at, h.to_at)) AS completeThrough
      FROM stage_session_work_history h
      LEFT JOIN session_work_coverage w USING (host, session_id)
      LEFT JOIN stage_session_work_coverage fresh USING (host, session_id)
      LEFT JOIN session_spans s USING (host, session_id)
      LEFT JOIN stage_session_spans p USING (host, session_id)
      WHERE h.measuring_again = 0 AND (h.disposition = 'retained' OR (?3 AND h.disposition = 'recovered'))
    )
    SELECT * FROM candidates WHERE since < ?2 ORDER BY host, sessionId`);
  const markReplacement = db.query(
    "UPDATE stage_session_work_history SET measuring_again = 1 WHERE host = ? AND session_id = ?"
  );
  // Each read session's interval extent, `[host, session, first, last]`, until certification.
  const extents = new Map<string, [string, string, number, number]>();
  // `busy` is 1 when a reader kept the checkpoint from finishing, so the WAL was not truncated.
  const walCheckpoint = db.query<{ busy: number }, []>("PRAGMA wal_checkpoint(TRUNCATE)");
  const marker = db.query("INSERT INTO stage_markers VALUES (?, ?, ?, ?, ?, ?, ?, ?)");
  const keepDispatchMarks = db.query(`INSERT INTO stage_markers SELECT ${tableColumns.markers}
    FROM markers m WHERE m.id LIKE '${dispatchMarkerId}%' AND m.at >= ?1 AND m.at < ?2
    ON CONFLICT (issue_key, id) DO NOTHING`);
  const coverage = db.query("INSERT INTO stage_coverage VALUES (?, ?, ?, ?, ?, ?)");
  const transcriptHold = db.query(
    "INSERT OR REPLACE INTO stage_transcript_holds (host, held_since) VALUES (?, ?)"
  );
  const publishReplicaNotices = db.query(`INSERT INTO coverage (source, state, detail)
    SELECT source, 'unknown', ? FROM (
      SELECT source FROM replica_coverage_notices
      UNION SELECT source FROM replica_pending_reads
      UNION SELECT source FROM replica_retained_sessions
    )`);
  const hasUnverifiedSurfaceReads = db.query(
    `SELECT 1 FROM surface_preparations p LEFT JOIN surface_replica_reads r USING (surface)
     WHERE p.generation_id IS NOT NULL AND p.generation_id IS NOT r.generation_id LIMIT 1`
  );
  // The projects the generation knows, whose stage marks the writer reads one at a time.
  const knownProjects = db.query<{ project: string }, []>(
    "SELECT DISTINCT project FROM stage_issues"
  );
  const memberIssueKeys = db.query<{ issue_key: string }, []>(
    "SELECT DISTINCT issue_key FROM stage_memberships"
  );
  // A project's issues, which the stage visits read takes in parts. An issue known only
  // through a membership has no row in `stage_issues` until this refresh's issue step ends.
  const refusedIssues = db.query<
    { issue_key: string; project: string; refused_at: number; revision: string },
    []
  >("SELECT issue_key, project, refused_at, revision FROM stage_issues_refused");
  const projectIssueKeys = db.query<{ issue_key: string }, [string]>(
    `SELECT issue_key FROM stage_issues WHERE project = ?1
    UNION
    SELECT issue_key FROM stage_memberships WHERE substr(issue_key, 1, length(?1) + 1) = ?1 || '-'
    ORDER BY issue_key`
  );
  const missingStageMarks = db.query<{ project: string; since: number }, []>(
    "SELECT project, since FROM stage_marks_missing"
  );
  // Readers count these per selection. The causes are the keys of `uncountedWork` in selection.ts.
  const clearUncountedWork = db.query("DELETE FROM uncounted_work");
  const uncountedWork = db.query(`INSERT INTO uncounted_work
    SELECT m.host, m.session_id, CASE
      WHEN f.host IS NOT NULL THEN 'recovery_unavailable'
      WHEN r.refused = 1 THEN 'refused' WHEN r.certified = 1 THEN 'unmeasured' ELSE 'waiting' END
    FROM (SELECT host, session_id FROM memberships UNION SELECT host, session_id FROM experiment_memberships) m
    LEFT JOIN stage_interval_revisions r USING (host, session_id)
    LEFT JOIN stage_failed_recovery f USING (host, session_id)
    WHERE f.host IS NOT NULL OR NOT EXISTS (
      SELECT 1 FROM session_work_coverage w WHERE w.host = m.host AND w.session_id = m.session_id
    )`);
  const stampUncountedWork = db.query("UPDATE generation SET uncounted_work_generation_id = ?");
  let refreshing = false;
  let publishMs: number | null = null;

  const stampIndexes = db.query(`INSERT INTO timeline_index_generation VALUES (1, ?)
    ON CONFLICT(singleton) DO UPDATE SET generation_id = excluded.generation_id`);
  function prepareTimelineIndexes(id: string, full: boolean) {
    publishActivityIndex(db, full);
    stampIndexes.run(id);
  }
  const ensureTimelineIndexes = db.transaction(function prepareSavedGeneration(): boolean {
    const saved = reader.current();
    if (!saved || reader.hasTimelineIndexes(saved.id)) return false;
    prepareTimelineIndexes(saved.id, true);
    stampCommit(db);
    return true;
  });

  const inTransaction = db.transaction((run: () => void) => run());
  function stageEach<Row>(rows: Iterable<Row>, write: (row: Row) => void) {
    inTransaction(() => {
      for (const row of rows) write(row);
    });
  }
  function stageWrites() {
    let writes: (() => void)[] = [];
    const flush = () => {
      const batch = writes;
      writes = [];
      if (batch.length > 0) stageEach(batch, (write) => write());
    };
    return {
      add(write: () => void) {
        writes.push(write);
        if (writes.length >= stageBatchRows) flush();
      },
      async *read<Row>(rows: AsyncIterable<Row> | Iterable<Row>) {
        try {
          yield* rows;
        } catch (error) {
          try {
            flush();
          } catch (stageError) {
            if (stageError instanceof Error && stageError.cause === undefined)
              stageError.cause = error;
            throw stageError;
          }
          throw error;
        }
        flush();
      },
    };
  }

  // The surfaces whose writes the last publish kept, for their `published` callbacks.
  let keptSteps: RefreshStep[] = [];
  const publish = db.transaction(function publishGeneration(
    cut: ObservedCut,
    previous: Generation | null,
    incremental: boolean,
    apply: WriteGeneration[],
    surfaces: Awaited<ReturnType<typeof prepareSurfaces>>,
    surfaceBudgetMs: number,
    experimentDefinition: string | null,
    unavailable: ReadonlySet<string> | null
  ): Generation {
    if ((reader.current()?.id ?? null) !== (previous?.id ?? null))
      throw new Error("The published generation changed during refresh.");
    if (unavailable !== null && previous !== null && replicaRecoveryReady.get()?.ready !== 1)
      adoptLegacyReplicaRecovery(db);
    const id = crypto.randomUUID();
    const fromDay = previous
      ? Math.ceil(Math.max(cut.from, previous.from) / workDayMs) * workDayMs
      : 0;
    const toDay = previous ? Math.floor(Math.min(cut.to, previous.to) / workDayMs) * workDayMs : 0;
    const compare = fromDay < toDay && previous !== null && spansDescribe(db, previous.id);
    if (compare && previous) {
      stageCommonWorkMembers(db);
      stageProjectWorkDays(db, fromDay, toDay, 0, previous.id);
    }
    releaseHeldChanges();
    stageKeptRows(db, !incremental);
    for (const table of names) {
      if (incremental && (table === "activity" || table === "markers")) {
        const outside =
          table === "markers"
            ? "host IS NULL OR session_id IS NULL OR at < ? OR at >= ?"
            : "at < ? OR at >= ?";
        db.query(`DELETE FROM ${table} WHERE ${outside}`).run(cut.from, cut.to);
        const changedKeys = "SELECT host, session_id FROM changed_sessions";
        const replaced =
          table === "markers"
            ? `${changedKeys} UNION ALL SELECT * FROM (${missingLinkedKeys} EXCEPT ${heldKeys})`
            : changedKeys;
        db.query(`DELETE FROM ${table} WHERE (host, session_id) IN (${replaced})`).run();
        if (table === "activity")
          db.query(`DELETE FROM activity AS a WHERE at >= ? AND at < ?
            AND (host, session_id) IN (SELECT host, session_id FROM stage_activity_boundary)
            AND NOT EXISTS (
              SELECT 1 FROM stage_cut_held h WHERE h.host = a.host AND h.session_id = a.session_id
            )
          `).run(cut.from, Math.floor(cut.from / 60_000) * 60_000 + 60_000);
      } else {
        db.query(`DELETE FROM ${table}`).run();
      }
      if (table === "interval_revisions") {
        db.run(`INSERT INTO interval_revisions
          SELECT r.host, r.session_id, r.revision FROM stage_interval_revisions r
          WHERE NOT EXISTS (
            SELECT 1 FROM stage_session_work_history h WHERE (h.host, h.session_id) = (r.host, r.session_id)
          )
          UNION ALL
          SELECT host, session_id, revision FROM stage_session_work_history WHERE revision IS NOT NULL`);
        continue;
      }
      const columns = tableColumns[table];
      db.query(`INSERT INTO ${table} (${columns}) SELECT ${columns} FROM stage_${table}`).run();
    }
    db.run("DELETE FROM held_sessions");
    db.run(`INSERT INTO held_sessions SELECT host, session_id, first_held_at, refreshes, data_at
      FROM stage_held_sessions`);
    db.run("DELETE FROM cut_held_sessions");
    db.run("INSERT INTO cut_held_sessions SELECT host, session_id, data_at FROM stage_cut_held");
    if (incremental && previous) {
      db.run(
        `WITH members AS MATERIALIZED (
          SELECT host, session_id FROM memberships UNION SELECT host, session_id FROM experiment_memberships
        )
        DELETE FROM session_cut_notes AS n WHERE generation_id <> ? OR (host, session_id) IN (
        SELECT host, session_id FROM changed_sessions
        UNION SELECT host, session_id FROM stage_changed_work
      ) OR NOT EXISTS (SELECT 1 FROM members m WHERE m.host = n.host AND m.session_id = n.session_id)`,
        [previous.id]
      );
      db.run("UPDATE session_cut_notes SET generation_id = ?", [id]);
    } else db.run("DELETE FROM session_cut_notes");
    db.run(
      `INSERT OR REPLACE INTO session_cut_notes
      SELECT host, session_id, ?, CASE WHEN state LIKE 'approximate%' THEN 'approximate' ELSE 'unknown' END,
        state, NULL FROM stage_session_rows`,
      [id]
    );
    db.run(
      `INSERT OR REPLACE INTO session_cut_notes
      SELECT host, session_id, ?, 'held', reason, data_at FROM stage_held_sessions`,
      [id]
    );
    db.run("DELETE FROM waiting_members");
    db.run("INSERT INTO waiting_members SELECT * FROM stage_waiting_members");
    for (const table of waitingTables) {
      db.run(`DELETE FROM waiting_${table}`);
      db.run(`INSERT INTO waiting_${table} (${tableColumns[table]})
        SELECT ${tableColumns[table]} FROM stage_waiting_${table}`);
    }
    publishWorkSums(db, !incremental, cut.from, id);
    publishSessionSpans(db, !incremental, cut.from, cut.to);
    if (!incremental) for (const table of rawWorkTables) db.run(`DELETE FROM ${table}`);
    clearUncountedWork.run();
    uncountedWork.run();
    stampUncountedWork.run(id);
    const rebuildIndexes = !incremental || !previous || !reader.hasTimelineIndexes(previous.id);
    prepareTimelineIndexes(id, rebuildIndexes);
    // Surface steps use the same generation checks as readers. The stamps become visible
    // outside the writer only when this transaction commits.
    checkpoint.run(
      id,
      cut.from,
      cut.to,
      cut.observedAt,
      Date.now(),
      experimentDefinition,
      Number(unavailable !== null)
    );
    if (compare) stageProjectWorkDays(db, fromDay, toDay, 1, id);
    publishProjectWorkFalls(db, id);
    for (const write of apply) {
      if (write(db, id) !== undefined) throw new Error("A refresh step must write synchronously.");
    }
    recordIssueTimelineWithdrawalScope(db);
    keptSteps = writeSurfaces(db, surfaces, id, cut.observedAt, surfaceBudgetMs, unavailable);
    if (unavailable !== null) publishCoreReplicaRead(db, unavailable, !incremental);
    const replicaNotices = publishReplicaNotices.run(replicaStatusUnavailable).changes;
    const publishedAt = Date.now();
    finishPublication.run(
      id,
      publishedAt,
      Number(
        unavailable !== null && replicaNotices === 0 && hasUnverifiedSurfaceReads.get() === null
      )
    );
    recordRefreshTime.run(Math.max(0, publishedAt - cut.observedAt));
    keepRecentRefreshTimes.run(recentRefreshes);
    // Every row this transaction writes, the surfaces' and any table built from them before it
    // commits, is of this commit: a writer path that commits rows outside it stamps its own.
    stampCommit(db);
    return {
      id,
      from: cut.from,
      to: cut.to,
      observedAt: cut.observedAt,
      publishedAt,
      refreshError: null,
    };
  });

  const model: Model = {
    ...reader,
    lastPublishMs: () => publishMs,
    ensureTimelineIndexes: () => ensureTimelineIndexes.immediate(),
    hasCertifiedGeneration,
    sameExperimentSource: (sources) =>
      (sources.proveReplica === undefined || replicaRecoveryReady.get()?.ready === 1) &&
      savedExperimentSource.get(experimentDefinitionOf(sources))?.same === 1,
    async refresh(
      sources,
      { from, to, observedAt: requestedObservation, clockBoundMs },
      signal,
      steps = [],
      {
        surfaceBudgetMs = surfaceStepBudgetMs,
        newMemberLimit = newMemberRefreshLimit,
        onOperation,
        revision: releaseRevision = "",
        now = Date.now,
      } = {}
    ) {
      const observedAt = requestedObservation ?? Date.now();
      // A progress report only informs the service; a report that fails must not stop the refresh.
      let reportFailed = false;
      const stage = (name: string) => {
        try {
          onOperation?.(name);
        } catch (cause) {
          if (!reportFailed) console.warn("Activity could not report the refresh stage.", cause);
          reportFailed = true;
        }
        return name;
      };
      if (refreshing) throw new Error("A refresh is already in progress.");
      refreshing = true;
      publishMs = null;
      let previous: Generation | null = null;
      let operation = stage("validating the refresh cut");
      try {
        previous = reader.current();
        if (![from, to, observedAt].every(Number.isSafeInteger) || from >= to || to > observedAt)
          throw new Error("Invalid refresh cut.");
        signal.throwIfAborted();
        if (previous && observedAt < previous.observedAt)
          throw new Error("The observation cut cannot move backwards.");
        const cut: ObservedCut = {
          from,
          to,
          observedAt,
          previous: previous?.observedAt ?? null,
          ...(requestedObservation !== undefined && clockBoundMs !== undefined
            ? { clockBoundMs }
            : {}),
        };
        if (sources.proveReplica) {
          operation = stage("checking the store replica");
          await sources.proveReplica(signal);
        }
        operation = "reading the surface settings";
        const surfaceSteps = typeof steps === "function" ? steps() : steps;
        operation = stage("preparing the read model");
        for (const table of names) db.query(`DELETE FROM stage_${table}`).run();
        db.query("DELETE FROM changed_sessions").run();
        db.run("DELETE FROM stage_activity_boundary");
        db.run("DELETE FROM stage_changed_work");
        db.run("DELETE FROM stage_retained_work");
        db.run("DELETE FROM stage_failed_recovery");
        db.query("DELETE FROM stage_work_hours").run();
        db.query("DELETE FROM stage_previous_work_hours").run();
        db.query("DELETE FROM stage_previous_work_spans").run();
        db.query("DELETE FROM stage_session_work_history").run();
        db.query("DELETE FROM stage_interval_sessions").run();
        db.query("DELETE FROM stage_session_spans").run();
        db.run("DELETE FROM stage_held_sessions");
        db.run("DELETE FROM stage_session_rows");
        db.run("DELETE FROM stage_cut_held");
        db.run("DELETE FROM stage_link_keys");
        const replicaChecked = sources.proveReplica !== undefined;
        let sessionCut = cut;
        const staged = stageWrites();
        const unavailableAtStart = replicaChecked ? new Set(unavailableReplicaStatus()) : null;
        const inheritedReplicaReads =
          replicaChecked && previous !== null && replicaRecoveryReady.get()?.ready !== 1;
        const recoveringReplica =
          inheritedReplicaReads ||
          (unavailableAtStart !== null &&
            pendingReplicaSources(db, coreReplicaRead).some(
              (source) => !unavailableAtStart.has(source)
            ));
        const delta =
          previous &&
          hasCertifiedGeneration() &&
          !recoveringReplica &&
          sources.changedSessions &&
          (!sources.experiments || experimentCoverage.get() !== null) &&
          from >= previous.from &&
          from <= previous.to &&
          to >= previous.to
            ? { ...cut, previousTo: previous.to }
            : null;
        let sameProjectsVisible = true;
        let provedProjects: string[] | undefined;
        if (sources.visibleProjects) {
          operation = stage("reading project visibility");
          const kept = keptVisibleProjects.all();
          const visible = await sources.visibleProjects(kept, signal);
          signal.throwIfAborted();
          stageEach(visible, ({ project, issueKey }) => visibleProject.run(project, issueKey));
          const witnesses = new Map(visible.map(({ project, issueKey }) => [project, issueKey]));
          provedProjects = [...witnesses.keys()];
          if (previous)
            holdIssueTimelineVisibility(
              db,
              previous.id,
              kept.filter(({ project }) => !witnesses.has(project)).map(({ project }) => project)
            );
          sameProjectsVisible =
            kept.every(({ project, issueKey }) => witnesses.get(project) === issueKey) &&
            keepsVisibleRows(
              kept.map(({ project }) => project),
              witnesses.keys(),
              keptIssueProjects.all().map(({ project }) => project)
            );
        }
        if (previous) retainLegacyIssueTimelineVisibility(db, previous.id);
        const recoveringLegacy =
          !sources.issueTimeline &&
          provedProjects !== undefined &&
          issueTimelineVisibility(db, provedProjects).held;
        const dispatchDelta = sameProjectsVisible && !recoveringLegacy ? delta : null;
        operation = stage("reading issues");
        const issueDelta =
          dispatchDelta !== null &&
          issueEventsReady.get()?.ready === 1 &&
          issueTreeReady.get()?.ready === 1;
        let unknownSnapshots = 0;
        // A kept snapshot whose issue has no kept parent, which a writer that kept no tree leaves.
        let unknownParents = 0;
        if (issueDelta) keepParents.run();
        for await (const row of staged.read(
          sources.issues(issueDelta ? dispatchDelta : { ...cut, previous: null }, signal)
        )) {
          signal.throwIfAborted();
          const kept = issueDelta && row.order ? keptIssue.get(row.key) : null;
          const order = row.order && {
            newest: kept && kept.newest > row.order.newest ? kept.newest : row.order.newest,
            snapshot:
              kept?.snapshot != null && !(row.order.snapshot && row.order.snapshot > kept.snapshot)
                ? kept.snapshot
                : row.order.snapshot,
          };
          const keepSnapshot = kept != null && order?.snapshot === kept.snapshot;
          staged.add(() => {
            issue.run(
              row.key,
              kept && order?.newest === kept.newest ? kept.project : row.project,
              keepSnapshot ? kept.title : row.title,
              keepSnapshot ? kept.status : row.status
            );
            if (order) issueOrder.run(row.key, order.newest, order.snapshot);
            if (keepSnapshot) {
              const parent = keptParent.get(row.key);
              if (parent === null) unknownParents++;
              treeNode.run(
                row.key,
                kept && order?.newest === kept.newest ? kept.project : row.project,
                kept.title,
                kept.status,
                parent?.parent ?? null,
                parent?.parent_known ?? 0
              );
            } else {
              // Dispatch names an issue's ancestors nearest first, so the first is its parent.
              treeNode.run(
                row.key,
                kept && order?.newest === kept.newest ? kept.project : row.project,
                row.title,
                row.status,
                row.ancestors?.[0] ?? null,
                row.ancestors === null ? 0 : 1
              );
            }
            // A source with no read of every snapshot gives each issue's newest snapshot alone.
            if (!sources.issueParents && row.ancestors !== null)
              snapshotParents(row.key, row.ancestors, row.order?.snapshot ?? null);
          });
          if (order ? order.snapshot === null : row.ancestors === null) unknownSnapshots++;
        }
        if (issueDelta) {
          unknownSnapshots += keptWithoutSnapshot.get()?.n ?? 0;
          keepIssues();
        }
        if (sources.issueParents) {
          for await (const row of staged.read(
            sources.issueParents(issueDelta ? dispatchDelta : { ...cut, previous: null }, signal)
          )) {
            signal.throwIfAborted();
            staged.add(() =>
              parentRecords(
                row.key,
                { parent: row.parent, known: row.parentKnown, event: row.event, owner: row.owner },
                row.known
              )
            );
          }
        }
        if (sources.claims) {
          const claimsDelta = dispatchDelta !== null && issueClaimsReady.get()?.ready === 1;
          for await (const row of staged.read(
            sources.claims(claimsDelta ? dispatchDelta : { ...cut, previous: null }, signal)
          )) {
            signal.throwIfAborted();
            staged.add(() => claimTime.run(row.issueKey, row.sessionId, row.at));
          }
          if (claimsDelta) keepClaims.run();
        }
        if (delta && sources.changedSessions) {
          operation = stage("reading session changes");
          for await (const row of staged.read(
            sources.changedSessions(
              {
                ...delta,
                previous: delta.previousTo,
                observedAt: Math.max(delta.observedAt, now()),
              },
              signal
            )
          )) {
            signal.throwIfAborted();
            staged.add(() => changed.run(row.host, row.sessionId));
          }
        }
        operation = stage("reading memberships");
        const keyable = delta !== null && linkKeysReady.get()?.ready === 1;
        if (keyable) pickLinkKeys.run(from, to);
        const keys = keyable ? linkKeys.all() : [];
        const named =
          keyable && keys.length <= memberKeyedSessions
            ? new Set(keys.map(({ host, sessionId }) => `${host}\u0000${sessionId}`))
            : undefined;
        if (named) keepLinks(from, to);
        const isNamed = (link: SessionKey) =>
          named === undefined || named.has(`${link.host}\u0000${link.sessionId}`);
        const rejected = (link: RejectedLink) => {
          if (!isNamed(link)) return;
          staged.add(() => {
            rejectedLink.run(
              link.issueKey,
              link.host,
              link.sessionId,
              link.startedAt,
              link.endedAt,
              Number(link.invalidKey),
              Number(link.noHost),
              Number(link.unreadable)
            );
            if (named && link.transcriptTo !== undefined)
              transcriptEnd.run(link.host, link.sessionId, link.transcriptTo);
          });
        };
        const linksWithoutRows = new Map<string, "loading" | "replaced" | "rowless">();
        for await (const row of staged.read(
          sources.memberships(named ? { ...cut, sessions: keys } : cut, signal, rejected)
        )) {
          signal.throwIfAborted();
          if (!isNamed(row)) continue;
          const sessionRowState = row.sessionRowState;
          if (sessionRowState && sessionRowState !== "approximate") {
            linksWithoutRows.set(`${row.host}\u0000${row.sessionId}`, sessionRowState);
            staged.add(() =>
              noteSessionRow.run(row.host, row.sessionId, `linked_${sessionRowState}`)
            );
            continue;
          }
          if (sessionRowState === "approximate")
            staged.add(() => noteSessionRow.run(row.host, row.sessionId, "approximate_membership"));
          const span = row.claimSpan ?? { from: row.startedAt, to: row.endedAt };
          const evidence =
            !row.evidence.includes("claim") &&
            claimedIn.get(row.issueKey, row.sessionId, span.from, span.to)
              ? evidenceOrder.filter((word) => word === "claim" || row.evidence.includes(word))
              : row.evidence;
          staged.add(() => {
            membership.run(
              row.issueKey,
              row.host,
              row.sessionId,
              row.title,
              row.role,
              row.startedAt,
              row.endedAt,
              JSON.stringify(evidence)
            );
            for (const period of mergeClaimPeriods(row.claimPeriods ?? []))
              claimPeriod.run(row.issueKey, row.host, row.sessionId, period.from, period.to);
            if (named && row.transcriptTo !== undefined)
              transcriptEnd.run(row.host, row.sessionId, row.transcriptTo);
          });
        }
        const links: LinkCoverage = {
          ...(linkCounts.get() ?? { invalidKey: 0, noHost: 0, unreadable: 0 }),
          hosts: linkHosts.all().map(({ host }) => host),
        };
        if (sources.experiments) {
          operation = stage("reading experiment memberships");
          const hosts = sources.experimentHosts;
          const definition = sources.experimentDefinition;
          const keyedSource =
            delta !== null &&
            definition !== undefined &&
            experimentKeysReady.get(definition)?.ready === 1;
          const rereads = keyedSource ? rereadExperiments.all() : [];
          const keyed = keyedSource && rereads.length <= experimentKeyedSessions;
          // The span read takes its frontier from the previous observation only when the last
          // generation's span read succeeded. After a missing view, no read saw the arrivals
          // since the last read that did, so the span read reads the whole window once.
          const wholeSpanRead =
            spanReadSucceeded.get(spanMembershipSource, spanReadDetail) === null;
          const experimentCut = keyed
            ? {
                ...cut,
                sessions: rereads,
                ...(wholeSpanRead ? { wholeSpanRead: true as const } : {}),
              }
            : cut;
          if (keyed) keepExperiments.run(from, to);
          // Each read reads the span members too: a session that only the spans name is in no
          // list of changed sessions.
          let spanCoverage: SpanCoverage | undefined;
          const rows = sources.experiments(
            experimentCut,
            signal,
            ({ host, sessionId, state }) =>
              staged.add(() => {
                const reason = state === "approximate" ? "unknown_membership" : state;
                noteExperimentCandidate.run(host, sessionId, reason);
                noteSessionRow.run(host, sessionId, reason);
              }),
            (reported) => {
              spanCoverage = reported;
            }
          );
          for await (const row of staged.read(rows)) {
            signal.throwIfAborted();
            if (row.approximate)
              staged.add(() =>
                noteSessionRow.run(row.host, row.sessionId, "approximate_membership")
              );
            const put = row.evidence === "experiment_tag" ? putSpanExperiment : putExperiment;
            staged.add(() => {
              put.run(
                row.experimentId,
                row.host,
                row.sessionId,
                row.title,
                row.role,
                row.startedAt,
                row.endedAt,
                JSON.stringify([row.evidence])
              );
              for (const tie of row.ties ?? [])
                putLabelTie.run(
                  row.experimentId,
                  tie.issueKey,
                  row.host,
                  row.sessionId,
                  tie.role,
                  tie.startedAt,
                  tie.endedAt
                );
            });
          }
          if (spanCoverage)
            coverage.run(
              spanMembershipSource,
              hosts?.modern ?? null,
              null,
              spanCoverage.state,
              spanCoverage.detail,
              null
            );
          const detail =
            "Membership uses transcripts committed before this generation's observation.";
          coverage.run(
            "experiment membership",
            hosts?.modern ?? null,
            null,
            "unknown",
            detail,
            null
          );
          coverage.run(
            "legacy trial membership",
            hosts?.legacy ?? null,
            null,
            "unknown",
            hosts?.legacy ? detail : "Legacy trials are not configured for this service.",
            null
          );
        }
        // A refresh reads each new member's whole window, so one that reads only what changed adds
        // at most `newMemberLimit` sessions that were no members of the last generation, the
        // newest work first. The others are no members of this generation: their membership rows
        // wait in `waiting_${table}` and nothing else of them is read, and a later refresh adds
        // them. They are new, not held: a held session was a member of the last generation.
        db.run("DELETE FROM stage_waiting_members");
        for (const table of waitingTables) db.run(`DELETE FROM stage_waiting_${table}`);
        if (delta) {
          waitNewMembers.run(observedAt, Math.max(0, newMemberLimit));
          const waiting = waitingCount.get()?.n ?? 0;
          if (waiting > 0) {
            for (const table of waitingTables) {
              const columns = tableColumns[table];
              db.run(`INSERT INTO stage_waiting_${table} (${columns}) SELECT ${columns}
                FROM stage_${table} WHERE (host, session_id) IN (${waitingKeys})`);
              db.run(`DELETE FROM stage_${table} WHERE (host, session_id) IN (${waitingKeys})`);
            }
            coverage.run(
              sessionsBeingAddedSource,
              null,
              null,
              "partial",
              waitingMembersDetail(waiting, newMemberLimit),
              null
            );
          }
        }
        // A session that a committed batch names keeps no committed row at the cut when a later
        // batch's row replaced them; one that no committed batch names has not loaded its first
        // rows. Either way the membership reads miss it. Its absence is no end:
        // the session keeps its last data (memberships, claims, activity, markers, spans, work),
        // and the coverage says so with the reason. A session the store shows that is no member any
        // more leaves. A full refresh reads every member again, held sessions with them, so their
        // data is then of this cut and the coverage says that.
        if (previous && (sources.visibleSessions || linksWithoutRows.size > 0)) {
          const missing = missingMembers.all(from);
          if (missing.length > 0) {
            operation = stage("reading which sessions the store shows");
            const shown = new Set<string>();
            const unproven = new Map<string, HeldReason>();
            const visible = sources.visibleSessions?.(
              { ...cut, sessions: missing },
              signal,
              ({ host, sessionId, state }) => {
                unproven.set(
                  `${host}\u0000${sessionId}`,
                  state === "approximate" ? "membership" : state
                );
              }
            );
            for await (const row of visible ?? []) {
              signal.throwIfAborted();
              shown.add(`${row.host}\u0000${row.sessionId}`);
            }
            const released: string[] = [];
            const previousObservedAt = previous.observedAt;
            stageEach(missing, ({ host, sessionId }) => {
              const key = `${host}\u0000${sessionId}`;
              const reason = linksWithoutRows.get(key) ?? unproven.get(key);
              if (reason === undefined && (shown.has(key) || !visible)) return;
              const before = heldBefore.get(host, sessionId);
              const firstHeldAt = before?.firstHeldAt ?? observedAt;
              const refreshes = (before?.refreshes ?? 0) + 1;
              if (refreshes >= heldRefreshLimit || observedAt - firstHeldAt > heldTimeLimitMs) {
                released.push(`${host} ${sessionId}`);
                return;
              }
              holdSession.run(
                host,
                sessionId,
                firstHeldAt,
                refreshes,
                delta === null && reason === undefined
                  ? observedAt
                  : (before?.dataAt ?? previousObservedAt),
                reason ?? "loading"
              );
            });
            if (released.length > 0)
              console.warn(
                `Activity let ${released.length} sessions leave after ${heldRefreshLimit} refreshes or an hour without proving their membership: ${released.join(", ")}`
              );
            keepHeldMemberships(previous.id);
            // One line for each host and reason; the receipt shows lines without a host in every scope.
            for (const { host, reason, sessions, dataAt } of heldByHost.all())
              coverage.run(
                heldSessionsSource[reason],
                null,
                null,
                "partial",
                heldSessionsDetail(host, sessions, dataAt, reason),
                null
              );
          }
        }
        // After the capped refresh moved its waiting members out: a waiting member gets its span
        // when a later refresh adds it.
        if (sources.experiments) observeSpanMembers.run();
        const experimentSessions = experimentKeys.all();
        if (sources.intervalRevisions) {
          operation = stage("reading classifier revisions");
          const unread: SessionKey[] = [];
          let unreadCode = 0;
          const readRevisions = async (revisionCut: ReadCut) => {
            try {
              for await (const row of staged.read(
                sources.intervalRevisions?.(revisionCut, signal) ?? []
              )) {
                signal.throwIfAborted();
                const certified = row.certified === true ? 1 : 0;
                const refused = row.refused === true ? 1 : 0;
                staged.add(() => {
                  revision.run(certified, refused, row.host, row.sessionId, row.revision);
                  revisionAnswer.run(row.host, row.sessionId, row.revision, certified, refused);
                });
              }
            } catch (error) {
              if (signal.aborted || !(error instanceof UnreadSessionsError)) throw error;
              unread.push(...error.sessions);
              unreadCode = error.clickHouseCode;
            }
          };
          const since =
            delta && sources.revisionChanges && revisionAnswersReady.get()?.ready === 1
              ? lastRevisionRun.get()?.revision
              : undefined;
          const moved =
            delta && since !== undefined
              ? await sources.revisionChanges?.(delta, since, signal)
              : null;
          if (moved) {
            db.run("DELETE FROM stage_revision_keys");
            stageEach(moved, ({ host, sessionId, revision }) => {
              const kept =
                revision === undefined ? undefined : keptRevision.get(host, sessionId)?.revision;
              if (revision === undefined || kept === undefined || BigInt(revision) > BigInt(kept))
                revisionKey.run(host, sessionId);
            });
            pickRevisionKeys();
            const keys = revisionKeys.all();
            if (keys.length > 0) await readRevisions({ ...cut, sessions: keys });
            keepRevisionAnswers();
          } else {
            await readRevisions(cut);
            if (experimentSessions.length > 0)
              await readRevisions({ ...cut, sessions: experimentSessions });
          }
          if (unread.length > 0) {
            // The store did not answer for these sessions. Each keeps its last revision as a
            // certificate that waits: its certified work stays counted through its last frontier,
            // as for any pending certificate, and the next refresh reads its revision again,
            // because it keeps no answer.
            stageEach(unread, ({ host, sessionId }) => {
              keepLastRevision.run(host, sessionId);
              forgetRevisionAnswer.run(host, sessionId);
            });
            console.error(
              `Activity could not read the classifier revisions of ${unread.length} sessions (ClickHouse ${unreadCode}); they keep their last certified work.`
            );
          }
          // The read of every member's revisions reads the store's members, which include the
          // sessions that wait to be added; their revisions are read again when they are added.
          for (const table of ["stage_interval_revisions", "stage_revision_answers"])
            db.run(`DELETE FROM ${table}
              WHERE (host, session_id) IN (${waitingKeys})
                OR (host, session_id) IN (${missingLinkedKeys})`);
        }
        const readProofs =
          sources.recoverableWork && sources.recoverableWorkProofs
            ? sources.recoverableWorkProofs.bind(sources)
            : undefined;
        const freshKeys: (SessionKey & { revision: string })[] = [];
        const recoveryKeys: RecoverableWorkCut["sessions"][number][] = [];
        const verifiedSavedWork = previous && workSumsReady.get()?.ready === 1;
        const unresolvedRecovery = new Map<string, SessionKey>();
        const recoveryDeadline = new AbortController();
        const budgetExpired = new Error("30-second recovery budget exhausted");
        let recoveryMsLeft = 30_000;
        const readRecovery = async function* <Row extends SessionKey, Key extends SessionKey>(
          sessions: readonly Key[],
          read: (
            cut: Omit<RecoverableWorkCut, "sessions"> & { sessions: readonly Key[] },
            signal: AbortSignal
          ) => AsyncIterable<Row>,
          readOperation: RecoveryReadOperation
        ) {
          const ordered = sessions
            .map((row) => ({ row, end: recoveryEnd.get(row.host, row.sessionId)?.endAt ?? 0 }))
            .sort(
              (a, b) =>
                b.end - a.end ||
                a.row.host.localeCompare(b.row.host) ||
                a.row.sessionId.localeCompare(b.row.sessionId)
            )
            .map(({ row }) => row);
          const wanted = new Map(ordered.map((row) => [`${row.host}\u0000${row.sessionId}`, row]));
          const onReadFailure = (
            keys: readonly SessionKey[],
            cause: unknown,
            failedOperation: RecoveryReadOperation,
            budgetExhausted = false
          ) => {
            for (const { host, sessionId } of keys) {
              const key = `${host}\u0000${sessionId}`;
              if (!wanted.delete(key)) throw new Error("Unexpected failed recovery session.");
              unresolvedRecovery.set(key, { host, sessionId });
            }
            if (keys.length > 0) {
              const detail =
                cause === budgetExpired ? budgetExpired.message : recoveryFailureSummary(cause);
              const expired =
                budgetExhausted && cause !== budgetExpired ? `, ${budgetExpired.message}` : "";
              console.error(
                `Historical recovery ${failedOperation} read failed for ${keys.length} session${keys.length === 1 ? "" : "s"} (${detail}${expired}).`
              );
            }
          };
          signal.throwIfAborted();
          if (recoveryDeadline.signal.aborted) {
            onReadFailure(ordered, budgetExpired, readOperation);
            return;
          }
          const started = performance.now();
          const until = started + recoveryMsLeft;
          const timer = setTimeout(() => recoveryDeadline.abort(budgetExpired), recoveryMsLeft);
          let rows: AsyncIterator<Row> | undefined;
          try {
            rows = read(
              {
                ...cut,
                sessions: ordered,
                recoveryDeadline: recoveryDeadline.signal,
                onReadFailure,
              },
              signal
            )[Symbol.asyncIterator]();
            while (true) {
              signal.throwIfAborted();
              if (performance.now() >= until) recoveryDeadline.abort(budgetExpired);
              const next = await rows.next();
              if (performance.now() >= until) recoveryDeadline.abort(budgetExpired);
              signal.throwIfAborted();
              if (next.done) break;
              const row = next.value;
              if (!wanted.delete(`${row.host}\u0000${row.sessionId}`))
                throw new Error("Unexpected recovered session.");
              yield row;
            }
          } catch (error) {
            signal.throwIfAborted();
            if (error !== budgetExpired && !isRecoveryReadFailure(error)) throw error;
            onReadFailure([...wanted.values()], error, readOperation);
          } finally {
            try {
              await rows?.return?.();
            } finally {
              clearTimeout(timer);
              recoveryMsLeft -= performance.now() - started;
              if (recoveryMsLeft <= 0) recoveryDeadline.abort(budgetExpired);
            }
          }
        };
        const readRecoveryCatalog = async (sessions: RecoverableWorkCut["sessions"]) => {
          const proofs = new Map<string, RecoverableWorkProof>();
          if (readProofs && sessions.length > 0) {
            operation = stage("reading recoverable classifier proofs");
            for await (const proof of readRecovery(sessions, readProofs, "proofs")) {
              signal.throwIfAborted();
              const key = `${proof.host}\u0000${proof.sessionId}`;
              if (
                !/^\d+$/.test(proof.revision) ||
                !Number.isSafeInteger(proof.completeThrough) ||
                proof.completeThrough >= observedAt
              )
                throw new Error("Invalid recoverable classifier proof.");
              proofs.set(key, proof);
            }
          }
          return proofs;
        };
        const keepUnresolved = (session: SessionKey) => {
          if (!verifiedSavedWork) return false;
          unresolvedRecovery.set(`${session.host}\u0000${session.sessionId}`, session);
          return true;
        };
        if (verifiedSavedWork) {
          stageEach(retryCertificates.all(), (row) => {
            if (revisionRetreated(row.revision, row.savedRevision) && keepUnresolved(row))
              changeWork.run(row.host, row.sessionId);
          });
        }
        const keepRecovered = (
          proof: RecoverableWorkProof,
          saved: Pick<
            WorkCandidate,
            "savedRevision" | "savedThrough" | "savedFrom" | "savedTo" | "recoveryUnavailable"
          > | null
        ) => {
          if (
            !saved ||
            saved.savedRevision === null ||
            saved.savedThrough === null ||
            saved.savedFrom === null ||
            saved.savedTo === null
          )
            return false;
          const retreated =
            revisionRetreated(proof.revision, saved.savedRevision) ||
            proof.completeThrough < saved.savedThrough;
          if (saved.recoveryUnavailable) return retreated && keepUnresolved(proof);
          const sameProof =
            proof.revision === saved.savedRevision && proof.completeThrough === saved.savedThrough;
          const expands =
            from < saved.savedFrom || Math.min(to, saved.savedThrough) > saved.savedTo;
          if (!retreated && !(sameProof && (!expands || sources.previousIntervals))) return false;
          retainedWork.run(proof.host, proof.sessionId);
          return true;
        };
        const readCoverage = async () => {
          operation = stage("reading coverage");
          for (const row of await sources.coverage(cut, signal, links)) {
            const completeThrough =
              row.completeThrough ?? (row.state === "complete" ? row.through : null);
            coverage.run(row.source, row.host, row.through, row.state, row.detail, completeThrough);
            if (row.source === "transcripts" && row.host !== null && row.heldSince !== undefined)
              transcriptHold.run(row.host, row.heldSince);
          }
        };
        if (readProofs) await readCoverage();
        if (delta) {
          db.run(`INSERT OR IGNORE INTO changed_sessions
            SELECT new.host, new.session_id FROM stage_memberships new
            LEFT JOIN memberships old USING (issue_key, host, session_id) WHERE old.issue_key IS NULL
            UNION ALL
            SELECT old.host, old.session_id FROM memberships old
            LEFT JOIN stage_memberships new USING (issue_key, host, session_id) WHERE new.issue_key IS NULL`);
          db.query(`INSERT OR IGNORE INTO changed_sessions
            SELECT new.host, new.session_id FROM stage_experiment_memberships new
            LEFT JOIN experiment_memberships old USING (experiment_id, host, session_id)
            WHERE old.experiment_id IS NULL OR (?1 < ?2 AND coalesce(new.ended_at, new.started_at) >= ?1)
            UNION ALL
            SELECT old.host, old.session_id FROM experiment_memberships old
            LEFT JOIN stage_experiment_memberships new USING (experiment_id, host, session_id)
            WHERE new.experiment_id IS NULL`).run(delta.previousTo, delta.to);
          if (!readProofs && sources.intervalRevisions) {
            db.run(`INSERT OR IGNORE INTO changed_sessions
              SELECT new.host, new.session_id FROM stage_interval_revisions new
              LEFT JOIN interval_revisions old USING (host, session_id)
              WHERE new.revision IS NOT old.revision
              UNION ALL
              SELECT old.host, old.session_id FROM interval_revisions old
              LEFT JOIN stage_interval_revisions new USING (host, session_id) WHERE new.host IS NULL`);
          }
          if (!readProofs && (sources.intervalRevisions || sources.recoverableWork))
            recheckWork.run(sources.recoverableWork ? 1 : 0);
          db.run(
            "INSERT OR IGNORE INTO changed_sessions SELECT host, session_id FROM cut_held_sessions"
          );
          releaseHeldChanges();
          sessionCut = { ...delta, sessions: readChanges.all() };
        }
        if (readProofs) {
          const previousTo = delta?.previousTo ?? from;
          const pending = pendingWork.all();
          const requested = pending.flatMap(({ host, sessionId, revision }) =>
            revision === null ? [] : [{ host, sessionId, revision }]
          );
          const proofs = await readRecoveryCatalog(requested);
          stageEach(pending, (row) => {
            const { host, sessionId, savedThrough } = row;
            const proof = proofs.get(`${host}\u0000${sessionId}`);
            if (!proof || !keepRecovered(proof, row)) {
              const canRead = proof && proof.completeThrough > from;
              if (canRead) recoveryKeys.push({ host, sessionId, revision: proof.revision });
              if (canRead || savedThrough !== null) changeWork.run(host, sessionId);
            }
          });
          stageEach(freshWork.all(delta === null ? 0 : 1, to, previousTo), (row) => {
            const {
              host,
              sessionId,
              revision,
              savedRevision,
              savedThrough,
              transcriptThrough,
              savedFrom,
              savedTo,
            } = row;
            if (unresolvedRecovery.has(`${host}\u0000${sessionId}`)) return;
            if (revision === null || transcriptThrough === null)
              throw new Error(
                "A certified session is missing its revision or transcript coverage."
              );
            if (
              revisionRetreated(revision, savedRevision) ||
              (savedThrough !== null && transcriptThrough < savedThrough)
            ) {
              retainedWork.run(host, sessionId);
              return;
            }
            if (
              delta &&
              savedRevision === revision &&
              !row.recoveryUnavailable &&
              savedThrough !== null &&
              savedFrom !== null &&
              savedTo !== null &&
              from >= savedFrom &&
              row.measuringAgain === 0 &&
              Math.min(to, transcriptThrough) <= Math.min(savedTo, savedThrough)
            ) {
              recoveredCoverage.run(host, sessionId, transcriptThrough);
              retainedWork.run(host, sessionId);
            } else {
              freshKeys.push({ host, sessionId, revision });
              changeWork.run(host, sessionId);
            }
          });
        }
        let writeIssueTimeline: WriteGeneration | undefined;
        let restoredProjects: string[] = [];
        const lastTimeline = issueTimelineCheckpoint(db);
        if (sources.issueTimeline) {
          operation = stage("reading certified issue timeline marks");
          const visibilityHeld = issueTimelineVisibility(
            db,
            provedProjects ?? issueTimelineHistoryProjects(db)
          ).held;
          const base =
            sameProjectsVisible && !visibilityHeld && !recoveringReplica ? lastTimeline : null;
          const received = await sources.issueTimeline(cut, base, signal);
          signal.throwIfAborted();
          const answer = requireIssueTimelineReceipt(received, observedAt);
          const withdrawn =
            answer.withdrawnProjects ??
            (lastTimeline &&
            answer.checkpoint.visibilityGeneration !== lastTimeline.visibilityGeneration
              ? issueTimelineHistoryProjects(db)
              : []);
          if (previous) holdIssueTimelineVisibility(db, previous.id, withdrawn);
          writeIssueTimeline = stageIssueTimeline(db, cut, withdrawn.length ? null : base, answer);
          restoredProjects =
            answer.base === null
              ? (provedProjects ?? answer.replacements.map(({ project }) => project)).filter(
                  (project) => !answer.withdrawnProjects?.includes(project)
                )
              : [];
        } else if (lastTimeline) {
          throw new IssueTimelineReadError("missing");
        }
        const markerCut = dispatchDelta ? sessionCut : { ...sessionCut, previous: null };
        operation = stage("reading markers");
        for await (const row of staged.read(
          sources.markers(
            writeIssueTimeline ? { ...markerCut, includePullMarks: false } : markerCut,
            signal
          )
        )) {
          signal.throwIfAborted();
          if (
            row.host !== undefined &&
            row.sessionId !== undefined &&
            linksWithoutRows.has(`${row.host}\u0000${row.sessionId}`)
          )
            continue;
          staged.add(() =>
            marker.run(
              row.issueKey,
              row.id,
              row.at,
              row.kind,
              row.label,
              row.href,
              row.host ?? null,
              row.sessionId ?? null
            )
          );
        }
        if (dispatchDelta) keepDispatchMarks.run(from, to);
        if (!delta && previous && linksWithoutRows.size > 0)
          db.query(`INSERT INTO stage_markers (${tableColumns.markers})
            SELECT ${tableColumns.markers} FROM markers
            WHERE at >= ? AND at < ? AND (host, session_id) IN (${heldLinkedKeys})
            ON CONFLICT (issue_key, id) DO NOTHING`).run(from, to);
        // Stage marks are marks, not measures: a project whose read fails publishes without its
        // stage marks, and the coverage says so. (The reader retries an unavailable store; a
        // read the store refuses, such as one past its memory limit, fails at once.)
        // Every other read keeps the rule that a failure keeps the last whole generation.
        const refusedAgain = new Map<string, { project: string; key: string; at: number }>();
        const stageGaps = new Map<
          string,
          { since: number; cause: string; unread?: { issues: number; of: number } }
        >();
        const publishedWithout: string[] = [];
        const completedStageProjects = new Set<string>();
        if (sources.stageMarkers && !writeIssueTimeline) {
          operation = stage("reading stage marks");
          const projects = new Set(knownProjects.all().map(({ project }) => project));
          for (const { issue_key: key } of memberIssueKeys.all()) {
            const separator = key.lastIndexOf("-");
            if (separator > 0) projects.add(key.slice(0, separator));
          }
          const missing = new Map(
            missingStageMarks.all().map(({ project, since }) => [project, since])
          );
          // The view files each visit under one project, but a visit that two project reads
          // both return must not fail the publish on the markers key.
          const stored = new Set<string>();
          // Issues the store refused for memory: a read of one costs the store that memory again
          // and returns nothing, so this refresh leaves them out, counts them as unread all the
          // same, and asks for them again after `stageRetryMs` or under a new release.
          const skipped = new Map<string, { key: string; refusedAt: number }[]>();
          for (const row of refusedIssues.all()) {
            if (row.revision !== releaseRevision) continue;
            // The project is the one the refusal was written under, not one read from the key.
            const waiting = { key: row.issue_key, refusedAt: row.refused_at };
            const keys = skipped.get(row.project);
            if (keys) keys.push(waiting);
            else skipped.set(row.project, [waiting]);
            // Every row stays, so a project this refresh never reaches keeps its own; a project
            // it reaches drops the rows whose wait had ended when its read was built.
            refusedAgain.set(`${row.project}\u0000${row.issue_key}`, {
              project: row.project,
              key: row.issue_key,
              at: row.refused_at,
            });
          }
          // After a read finds the store not answering (past the reader's retries, about two
          // minutes), the other projects are not read: in an outage each would wait as long.
          let unavailable: string | null = null;
          for (const project of [...projects].sort()) {
            const since = missing.get(project) ?? observedAt;
            if (unavailable !== null) {
              stageGaps.set(project, { since, cause: unavailable });
              continue;
            }
            const rows: MarkerRecord[] = [];
            const allKeys = projectIssueKeys.all(project).map(({ issue_key }) => issue_key);
            // The wait is measured when this project's own read is built, not once for the
            // refresh: a refresh can take longer than the wait itself.
            const readingAt = now();
            const waiting = (skipped.get(project) ?? []).filter(
              ({ key, refusedAt }) => allKeys.includes(key) && readingAt - refusedAt < stageRetryMs
            );
            const skippedKeys = waiting.map(({ key }) => key);
            const issueKeys = allKeys.filter((key) => !skippedKeys.includes(key));
            for (const { key } of skipped.get(project) ?? [])
              if (!skippedKeys.includes(key)) refusedAgain.delete(`${project}\u0000${key}`);
            if (waiting.length > 0 && issueKeys.length === 0) {
              // Every issue of the project waits, so the store is asked for nothing: an empty key
              // list would read the whole project, which is the read it refused in the first place.
              stageGaps.set(project, {
                since,
                cause: refusedForMemory,
                unread: { issues: skippedKeys.length, of: allKeys.length },
              });
              continue;
            }
            try {
              // The project's issues, so the read takes them in parts. Without them it would
              // read the whole project, which the store refuses past its memory limit.
              for await (const row of sources.stageMarkers(
                { ...sessionCut, issueKeys },
                project,
                signal,
                (issueKey, at) =>
                  refusedAgain.set(`${project}\u0000${issueKey}`, { project, key: issueKey, at })
              )) {
                signal.throwIfAborted();
                rows.push(row);
              }
            } catch (error) {
              if (signal.aborted) throw error;
              const cause = readFailureCause(error);
              stageGaps.set(project, { since, cause });
              if (error instanceof StoreUnavailableError) unavailable = cause;
              if (error instanceof UnreadIssuesError) {
                const unread = {
                  issues: error.issueKeys.length + skippedKeys.length,
                  of: allKeys.length,
                };
                stageGaps.set(project, { since, cause, unread });
                for (let start = 0; start < error.issueKeys.length; start += unreadKeysPerLine)
                  publishedWithout.push(
                    `Activity stored the stage marks of ${project} of every issue but ${unread.issues} of ${unread.of}. Unread issues (${start + 1} to ${Math.min(start + unreadKeysPerLine, error.issueKeys.length)}): ${error.issueKeys.slice(start, start + unreadKeysPerLine).join(", ")}.`
                  );
              } else {
                console.error(`Activity could not read the stage marks of ${project}.`, error);
                continue;
              }
            }
            if (!stageGaps.has(project) && skippedKeys.length > 0) {
              const cause = refusedForMemory;
              const unread = { issues: skippedKeys.length, of: allKeys.length };
              stageGaps.set(project, { since, cause, unread });
            }
            stageEach(rows, (row) => {
              const key = `${row.issueKey}\u0000${row.id}`;
              if (stored.has(key)) return;
              stored.add(key);
              marker.run(row.issueKey, row.id, row.at, row.kind, row.label, row.href, null, null);
            });
            if (recoveringLegacy && !stageGaps.has(project)) completedStageProjects.add(project);
          }
        }
        if (recoveringLegacy)
          restoredProjects = (provedProjects ?? []).filter(
            (project) => !sources.stageMarkers || completedStageProjects.has(project)
          );
        for (const [project, { since, cause, unread }] of stageGaps)
          coverage.run(
            "stage marks",
            null,
            null,
            "partial",
            stageMarksMissingDetail(project, since, cause, unread),
            null
          );
        stageEach(missingIssueKeys.all(), ({ issue_key: key }) => {
          const separator = key.lastIndexOf("-");
          if (separator < 1) throw new Error("Cannot determine the project of a referenced issue.");
          issue.run(key, key.slice(0, separator), null, null);
          treeNode.run(key, key.slice(0, separator), null, null, null, 0);
          unknownSnapshots++;
        });
        // Every staged write has run by now, so the count of kept snapshots without a parent is final.
        unknownSnapshots += unknownParents;
        const unplaced = stageIssueTree(db);
        if (!readProofs) await readCoverage();
        // Only a receipt proves an issue count complete, so the read model says so when it holds
        // a snapshot, and with it the parent, of every issue it read. The walk's own receipt says
        // whether the walk over the parents places every issue under a top-level issue, which each
        // read of an issue's tree depends on (`issueTreeSource`).
        if (unknownSnapshots > 0) {
          const detail =
            unknownSnapshots === 1
              ? "1 issue in the read model has no retained snapshot. Its title, state, and ancestors are unknown."
              : `${unknownSnapshots} issues in the read model have no retained snapshot. Their titles, states, and ancestors are unknown.`;
          coverage.run("issue snapshots", null, null, "partial", detail, null);
        } else {
          coverage.run("issue snapshots", null, to, "complete", null, to);
        }
        if (unplaced > 0) {
          coverage.run(
            issueTreeSource,
            null,
            null,
            "partial",
            unplacedIssuesDetail(unplaced),
            null
          );
        } else {
          coverage.run(issueTreeSource, null, to, "complete", null, to);
        }
        const spans = new Map<string, TranscriptSpan>();
        const stagePreviousWork = createWorkStager(db, from, to, "stage_previous_work_hours");
        function keepPriorIntervals(group: SessionIntervals) {
          const { host, sessionId, intervals, classified } = group;
          const proof = priorProof.get(host, sessionId);
          if (
            !proof?.savedRevision ||
            intervals.length === 0 ||
            intervals.some(({ revision }) => revision !== proof.savedRevision)
          )
            return;
          if (from >= proof.savedFrom && Math.min(to, proof.savedThrough) <= proof.savedTo) return;
          const start = Math.max(from, classified.from);
          const through = Math.min(to, proof.savedThrough);
          const end = Math.min(through, classified.to);
          if (start >= end) return;
          const observedSpan = spans.get(`${host}\u0000${sessionId}`);
          const savedSpan = savedTranscriptSpan.get(host, sessionId);
          const spanFrom = Math.max(
            from,
            Math.min(start, observedSpan?.from ?? start, savedSpan?.from ?? start)
          );
          const lastRecord = Math.max(observedSpan?.to ?? -Infinity, savedSpan?.last ?? -Infinity);
          staged.add(() => {
            stagePreviousWork(
              host,
              sessionId,
              intervals,
              { from: classified.from, to: end },
              { from: spanFrom, to: Math.min(through, Math.max(end, lastRecord)) }
            );
            recordPriorSpan.run(
              host,
              sessionId,
              spanFrom,
              Math.min(through, Math.max(end, lastRecord + 1))
            );
          });
        }
        if (delta === null && (experimentSessions.length > 0 || linksWithoutRows.size > 0))
          sessionCut = {
            ...cut,
            sessions: allSessionKeys
              .all()
              .filter(({ host, sessionId }) => !linksWithoutRows.has(`${host}\u0000${sessionId}`)),
          };
        const stageWork = createWorkStager(db, from, to);
        extents.clear();
        const rememberExtent = (
          key: string,
          host: string,
          sessionId: string,
          intervals: readonly { from: number; to: number }[]
        ) => {
          let first = Number.POSITIVE_INFINITY;
          let last = Number.NEGATIVE_INFINITY;
          for (const row of intervals) {
            first = Math.min(first, row.from);
            last = Math.max(last, row.to);
          }
          if (first < last) extents.set(key, [host, sessionId, first, last]);
        };
        if (sessionCut.sessions?.length !== 0) {
          operation = stage("reading activity");
          try {
            for await (const row of staged.read(sources.activity(sessionCut, signal))) {
              signal.throwIfAborted();
              staged.add(() => activity.run(row.host, row.sessionId, row.at, row.count));
            }
          } catch (error) {
            if (signal.aborted || !(error instanceof SessionCoverageError)) throw error;
            holdCutRefused(error.keys, previous, from, to);
          }
        }
        const boundaryMinute = Math.floor(from / 60_000) * 60_000;
        const boundaryEnd = Math.min(to, boundaryMinute + 60_000);
        if (delta && boundaryMinute < from) {
          refreshActivityBoundary.run(boundaryMinute, from, boundaryEnd);
          const sessions = activityBoundaryKeys.all();
          if (sessions.length > 0) {
            operation = stage("reading the first partial minute of activity");
            try {
              for await (const row of staged.read(
                sources.activity({ ...sessionCut, to: boundaryEnd, sessions }, signal)
              )) {
                signal.throwIfAborted();
                staged.add(() => activity.run(row.host, row.sessionId, row.at, row.count));
              }
            } catch (error) {
              if (signal.aborted || !(error instanceof SessionCoverageError)) throw error;
              for (const { host, sessionId } of error.keys)
                cutHeld.run(host, sessionId, previous?.observedAt ?? null, from, to);
              db.run(`DELETE FROM stage_activity WHERE (host, session_id) IN (
                SELECT host, session_id FROM stage_activity_boundary
                INTERSECT SELECT host, session_id FROM stage_cut_held
              )`);
            }
          }
        } else if (!delta && previous && linksWithoutRows.size > 0) {
          db.query(`INSERT INTO stage_activity (${tableColumns.activity})
            SELECT ${tableColumns.activity} FROM activity
            WHERE at >= ? AND at < ? AND (host, session_id) IN (${heldLinkedKeys})`).run(from, to);
        }
        for (const { host, sessions, dataAt } of cutHeldByHost.all())
          coverage.run(
            "sessions changed after the cut",
            null,
            null,
            dataAt === null ? "unknown" : "partial",
            dataAt === null
              ? unknownAfterCutDetail(host, sessions)
              : changedAfterCutDetail(host, sessions, dataAt),
            null
          );
        const spanCut =
          readProofs && delta ? { ...sessionCut, sessions: spanRefreshKeys.all() } : sessionCut;
        if (spanCut.sessions?.length !== 0) {
          const observe = createSpanStager(db);
          if (sources.transcriptSpans) {
            operation = stage("reading transcript spans");
            for await (const row of staged.read(
              sources.transcriptSpans(spanCut, signal, ({ host, sessionId, state }) =>
                staged.add(() => noteSessionRow.run(host, sessionId, state))
              )
            )) {
              signal.throwIfAborted();
              const key = `${row.host}\u0000${row.sessionId}`;
              if (spans.has(key)) throw new Error("A transcript span repeats a session.");
              spans.set(key, row);
              // The span ends at its last event; the observed span includes that instant.
              staged.add(() => observe(row.host, row.sessionId, row.from, row.to + 1));
            }
          }
        }
        if (delta)
          db.run(`INSERT OR IGNORE INTO stage_session_rows
            SELECT host, session_id, reason FROM session_cut_notes n
            WHERE n.state = 'approximate'
              AND (n.host, n.session_id) IN (${memberSessions})
              AND NOT EXISTS (
                SELECT 1 FROM changed_sessions c WHERE c.host = n.host AND c.session_id = n.session_id
              )
              AND NOT EXISTS (
                SELECT 1 FROM stage_changed_work w WHERE w.host = n.host AND w.session_id = n.session_id
              )`);
        for (const { host, state, sessions } of sessionRowsByHost.all())
          coverage.run(
            state.startsWith("approximate") ? approximateSessionsSource : unknownSessionsSource,
            null,
            null,
            state.startsWith("approximate") ? "partial" : "unknown",
            sessionRowsDetail(state, host, JSON.parse(sessions) as string[]),
            null
          );
        const intervalCut = readProofs
          ? { ...sessionCut, sessions: freshKeys }
          : unresolvedRecovery.size > 0
            ? {
                ...sessionCut,
                sessions: (sessionCut.sessions ?? allSessionKeys.all()).filter(
                  ({ host, sessionId }) => !unresolvedRecovery.has(`${host}\u0000${sessionId}`)
                ),
              }
            : sessionCut;
        if (intervalCut.sessions?.length !== 0) {
          operation = stage("reading classifier intervals");
          const seen = new Set<string>();
          for await (const group of staged.read(sources.intervals(intervalCut, signal))) {
            signal.throwIfAborted();
            const key = `${group.host}\u0000${group.sessionId}`;
            if (linksWithoutRows.has(key) || unresolvedRecovery.has(key)) continue;
            if (seen.has(key)) throw new Error("The interval source repeated a session.");
            seen.add(key);
            const proof = certifiable.get(group.host, group.sessionId);
            if (proof?.certified !== 1) {
              keepPriorIntervals(group);
              continue;
            }
            if (
              !readProofs &&
              revisionRetreated(
                proof.revision,
                priorProof.get(group.host, group.sessionId)?.savedRevision ?? null
              )
            ) {
              staged.add(() => retainedWork.run(group.host, group.sessionId));
              continue;
            }
            const revisions = new Set(group.intervals.map((row) => row.revision ?? null));
            staged.add(() => {
              for (const revision of revisions)
                intervalRevision.run(group.host, group.sessionId, revision);
            });
            if (revisions.size !== 1 || !revisions.has(proof.revision)) {
              keepPriorIntervals(group);
              continue;
            }
            staged.add(() =>
              stageWork(
                group.host,
                group.sessionId,
                group.intervals,
                group.classified,
                spans.get(key)
              )
            );
            rememberExtent(key, group.host, group.sessionId, group.intervals);
          }
        }
        operation = stage("certifying measured sessions");
        certifySessions.run(delta === null ? 0 : 1);
        if (sources.recoverableWork) {
          if (readProofs) {
            const missingFresh = freshKeys.filter(
              ({ host, sessionId }) => !stagedWorkCoverage.get(host, sessionId)
            );
            for (const proof of (await readRecoveryCatalog(missingFresh)).values())
              if (
                proof.completeThrough > from &&
                !keepRecovered(proof, priorProof.get(proof.host, proof.sessionId))
              )
                recoveryKeys.push({
                  host: proof.host,
                  sessionId: proof.sessionId,
                  revision: proof.revision,
                });
          }
          operation = stage("recovering classifier intervals");
          const sessions = readProofs
            ? recoveryKeys
            : recoverableSessions
                .all(delta === null ? 0 : 1)
                .filter(
                  ({ host, sessionId }) => !unresolvedRecovery.has(`${host}\u0000${sessionId}`)
                )
                .map(({ host, sessionId, revision }) => ({
                  host,
                  sessionId,
                  ...(revision === null ? {} : { revision }),
                }));
          const recoveryRevisions = new Map(
            recoveryKeys.map(({ host, sessionId, revision }) => [
              `${host}\u0000${sessionId}`,
              revision,
            ])
          );
          if (sessions.length > 0)
            for await (const group of staged.read(
              readRecovery(sessions, sources.recoverableWork.bind(sources), "intervals")
            )) {
              signal.throwIfAborted();
              const { host, sessionId, completeThrough } = group;
              const key = `${host}\u0000${sessionId}`;
              if (!Number.isSafeInteger(completeThrough) || completeThrough >= observedAt)
                throw new Error("Invalid recovered classifier group.");
              const end = Math.min(to, completeThrough);
              if (end <= from) continue;
              const intervals = group.intervals
                .filter((row) => row.from < end && row.to > from)
                .map((row) => (row.to <= end ? row : { ...row, to: end }));
              if (intervals.length === 0) continue;
              const effectiveRevision = intervals[0]?.revision;
              if (
                !effectiveRevision ||
                group.intervals.some((row) => row.revision !== effectiveRevision)
              )
                throw new Error("A recovered interval group must have one classifier revision.");
              if (readProofs) {
                const limit = recoveryRevisions.get(key);
                if (
                  !limit ||
                  !/^\d+$/.test(effectiveRevision) ||
                  BigInt(effectiveRevision) > BigInt(limit)
                )
                  throw new Error("A recovered interval group exceeded its revision limit.");
              }
              const saved = priorProof.get(host, sessionId);
              if (
                keepRecovered(
                  { host, sessionId, revision: effectiveRevision, completeThrough },
                  saved
                )
              ) {
                staged.add(() => clearStagedWork.run(host, sessionId));
                extents.delete(key);
                continue;
              }
              const span = spans.get(key);
              staged.add(() => {
                clearStagedWork.run(host, sessionId);
                stageWork(
                  host,
                  sessionId,
                  intervals,
                  {
                    from: group.classified.from,
                    to: Math.min(group.classified.to, completeThrough),
                  },
                  span && { ...span, to: Math.min(span.to, end) }
                );
                recoveredCoverage.run(host, sessionId, completeThrough);
                const measuringAgain =
                  saved?.savedRevision === effectiveRevision ? saved.measuringAgain : 0;
                recordRecoveredWork.run(
                  host,
                  sessionId,
                  from,
                  to,
                  measuringAgain,
                  effectiveRevision
                );
              });
              rememberExtent(key, host, sessionId, intervals);
            }
        }
        stageEach(unresolvedRecovery, ([key, session]) => {
          const { host, sessionId } = session;
          if (stagedWorkCoverage.get(host, sessionId)) return;
          failRecovery.run(host, sessionId);
          clearStagedWork.run(host, sessionId);
          extents.delete(key);
          if (priorProof.get(host, sessionId)) {
            changeWork.run(host, sessionId);
            retainedWork.run(host, sessionId);
          }
        });
        if (readProofs || unresolvedRecovery.size > 0) {
          const observe = createSpanStager(db);
          stageEach(changedRetainedWork.all(), ({ host, sessionId }) => {
            const extent = savedWorkExtent(host, sessionId);
            const saved = priorProof.get(host, sessionId);
            if (!extent || !saved) return;
            const start = Math.max(extent.from, saved.savedFrom);
            const end = Math.min(extent.to, saved.savedTo, saved.savedThrough);
            if (start < end) observe(host, sessionId, start, end);
          });
        }
        if (extents.size > 0) {
          const observe = createSpanStager(db);
          stageEach(countedSessions.all(), ({ host, sessionId }) => {
            const extent = extents.get(`${host}\u0000${sessionId}`);
            if (extent) observe(...extent);
          });
          extents.clear();
        }
        stageKeptWork(db, from, to);
        const previousIntervals = sources.previousIntervals?.bind(sources);
        if (previousIntervals) {
          const revisions = priorRevisionReads
            .all(from, to)
            .filter(({ host, sessionId }) => !unresolvedRecovery.has(`${host}\u0000${sessionId}`));
          if (revisions.length > 0) {
            operation = "reading previous certified intervals";
            for await (const group of staged.read(
              readRecovery<SessionIntervals, PriorIntervalRevision>(
                revisions,
                (request, readSignal) => previousIntervals(request, request.sessions, readSignal),
                "intervals"
              )
            )) {
              signal.throwIfAborted();
              keepPriorIntervals(group);
            }
            stageEach(revisions, ({ host, sessionId }) => {
              if (unresolvedRecovery.has(`${host}\u0000${sessionId}`))
                failRecovery.run(host, sessionId);
            });
          }
        }
        if (sources.workReplacements) {
          operation = "checking for replaced work inputs";
          const candidates = replacementCandidates.all(
            previous?.observedAt ?? null,
            observedAt,
            readProofs ? 1 : 0
          );
          if (candidates.length > 0) {
            const since = candidates.reduce(
              (min, candidate) => Math.min(min, candidate.since),
              observedAt
            );
            for await (const { host, sessionId } of staged.read(
              sources.workReplacements({ ...cut, previous: since }, candidates, signal)
            )) {
              signal.throwIfAborted();
              staged.add(() => markReplacement.run(host, sessionId));
            }
          }
        }
        const apply: WriteGeneration[] = [];
        if (restoredProjects.length > 0)
          apply.push((written) => {
            restoreIssueTimelineVisibility(written, restoredProjects);
          });
        // The gaps take effect with the generation: a project that reads again loses its row.
        if (writeIssueTimeline) apply.push(writeIssueTimeline);
        else if (sources.stageMarkers)
          apply.push((written) => {
            written.run("DELETE FROM stage_marks_missing");
            const keep = written.query("INSERT INTO stage_marks_missing VALUES (?, ?)");
            for (const [project, { since }] of stageGaps) keep.run(project, since);
            written.run("DELETE FROM stage_issues_refused");
            const refuse = written.query(
              "INSERT INTO stage_issues_refused (project, issue_key, refused_at, revision) VALUES (?, ?, ?, ?)"
            );
            for (const { project, key, at } of refusedAgain.values())
              refuse.run(project, key, at, releaseRevision);
            return undefined;
          });
        // A surface's step never stops the generation (see surface-steps.ts); only an abort does.
        operation = stage("preparing surface data");
        const surfaces = await prepareSurfaces(
          db,
          surfaceGenerationRead(
            db,
            "stage_experiment_memberships",
            sources.visibleProjects ? "stage_visible_projects" : null
          ),
          surfaceSteps,
          cut,
          signal,
          surfaceBudgetMs,
          unavailableAtStart,
          inheritedReplicaReads
        );
        signal.throwIfAborted();
        let unavailable: ReadonlySet<string> | null = null;
        if (sources.proveReplica) {
          operation = stage("rechecking the store replica");
          await sources.proveReplica(signal);
          unavailable = new Set(unavailableReplicaStatus());
        }
        signal.throwIfAborted();
        requireReplicaScope();
        operation = stage("publishing the generation");
        const started = performance.now();
        let published: Generation;
        try {
          published = withPublishCache(db, () =>
            publish.immediate(
              cut,
              previous,
              delta !== null,
              apply,
              surfaces,
              surfaceBudgetMs,
              experimentDefinitionOf(sources),
              unavailable
            )
          );
        } finally {
          publishMs = performance.now() - started;
        }
        // The publish committed: kept surfaces hear it before anything after it can throw.
        announcePublished(keptSteps, published.id);
        for (const line of publishedWithout) console.warn(line);
        keptSteps = [];
        // A publish writes the whole generation into the WAL. Once it is checkpointed, truncating
        // it gives its page-cache pages back to the read model file, which reads need resident.
        const checkpointed = walCheckpoint.get();
        if (checkpointed?.busy)
          console.warn(
            "Activity could not truncate the WAL after publishing: a reader was active."
          );
        return published;
      } catch (error) {
        // A stop that interrupts the refresh is no failure: the next writer refreshes again.
        if (signal.aborted) throw error;
        const code =
          error instanceof SQLiteError &&
          typeof error.code === "string" &&
          /^SQLITE_[A-Z0-9_]+$/.test(error.code)
            ? ` (${error.code})`
            : "";
        const reason =
          error instanceof HostCoverageError
            ? hostRefusalReason(error)
            : error instanceof ReplicaCutError
              ? error.reason === "replication status is unreadable"
                ? replicaRefreshFailure
                : `${replicaRefreshFailure} The replica check reported ${error.reason}.`
              : error instanceof IssueTimelineReadError
                ? error.message
                : `Activity refresh failed while ${operation}${code}.`;
        // Receipts show fixed words for any recorded failure; the service shows this reason until
        // the first generation, also before the writer's own report reaches it.
        db.transaction(() => {
          if (writeFailure.run(reason, previous?.id ?? null).changes === 0) return;
          stampCommit(db);
          if (error instanceof HostCoverageError)
            recordExperimentRefusal(
              db,
              "core",
              surfacePreparation(db, "experiment"),
              error,
              error.range ?? { from, to, observedAt }
            );
        }).immediate();
        // The page shows only the reason; the operator also needs the cause: its class and its
        // store or SQLite code (never the query or an answer). It comes after the record, so that
        // an error whose own fields throw cannot take the record with it.
        console.error(`Activity refresh failed while ${operation}: ${operatorCause(error)}.`);
        if (error instanceof IssueTimelineReadError) throw new Error(reason, { cause: error });
        throw new Error(reason);
      } finally {
        refreshing = false;
      }
    },
  };
  model.refresh = withReplicaScope(model.refresh);
  return model;
}
