import { type Database, SQLiteError } from "bun:sqlite";
import { ReplicaCutError } from "../sources/replica";
import {
  HostCoverageError,
  openLoadReason,
  recoveryFailureSummary,
  StoreAnswerError,
  StoreIncompleteError,
  StoreResponseError,
  StoreUnavailableError,
} from "../sources/store";
import type { ReadCut } from "../sources/types";
import { recordExperimentRefusal } from "./experiment-refusals";
import {
  historyReplicaSources,
  publishReplicaRead,
  replicaSourcesToRetry,
} from "./replica-recovery";

export type WriteGeneration = (db: Database, generation: string) => undefined;

export interface MergedPullCredit {
  repo: string;
  number: number;
}

const pullsSurface = "pulls";
const pullCreditsNotPrepared = "the Pulls credits for this observation could not be prepared";
const pullCreditsNotPublished = "the Pulls credits for this observation could not be published";

/**
 * A write that leaves earlier data for later. Data is complete from `completeFrom` to the cut's
 * end. The surface's own rows and the checkpoint publish together.
 */
export interface PartialWrite {
  write: WriteGeneration;
  completeFrom: number;
  /** An opted-in foreground write sets this to retract coverage from its previous checkpoint. */
  invalidates?: true;
  replacesHistory?: true;
  provedHistorySources?: readonly string[];
}

interface ReceiptOnlyWrite {
  write: WriteGeneration;
  completeFrom: null;
  receiptOnly: true;
}

/** An earlier part and any replica sources whose status the history read could not verify. */
export interface HistoryPart {
  write: WriteGeneration;
  completeFrom: number | null;
  /** A part writes more rows while other pending rows still require the same frontier. */
  keepsFrontier?: true;
  proof?: { unavailable: readonly string[] } | "committed";
}

/** A surface's last good preparation and its last failure. */
export interface SurfacePreparation {
  /** The generation its last kept write was published in; null when no write was ever kept. */
  generation: string | null;
  /** When the store was read for that write (the cut's `observedAt`). */
  observedAt: number | null;
  /** Null when the data is complete, otherwise the earliest complete time. */
  completeFrom: number | null;
  /** The `observedAt` of the first refresh that failed since the last kept write. */
  failedAt: number | null;
  /** The last failure as plain words, or as the owning surface's encoded receipt. */
  reason: string | null;
  /** A stalled history fill's last error, separate from the foreground refresh. */
  historyError?: string;
}

export interface SurfaceStepContext {
  /** The read model. The core sets `PRAGMA query_only` while steps prepare: read your own tables. */
  db: Database;
  /** Reads the generation of the cut, staged in prepare and published in prepareHistory. */
  generation: {
    experimentHosts(): readonly string[];
    hasExperimentMembers(): boolean;
    /**
     * The generation's experiment membership rows; absent where a caller gives no generation of
     * its own, so the published rows (`publishedExperimentMembers`) serve.
     */
    experimentMemberships?(): ExperimentMembers;
    /**
     * The projects whose Dispatch rows the store shows at this refresh, as the core's read found
     * them; null or absent when the core's source shows every project's rows. A step that keeps
     * Dispatch rows across refreshes keeps them only while `keepsVisibleRows` holds for this set.
     */
    visibleProjects?(): readonly string[] | null;
  };
  /** The surface's last good preparation, or null if it has none. */
  last: SurfacePreparation | null;
  /** A stored read that still needs replica verification cannot serve as an incremental base. */
  resetCheckpoint?: boolean;
  blockedHistorySources?: readonly string[];
  /** The merged credits the Pulls step is preparing for this publication. */
  pullCredits?: Promise<readonly MergedPullCredit[]>;
  /** Supplies the prepared merged credits from the Pulls step. */
  preparePullCredits?(credits: readonly MergedPullCredit[]): void;
  /** When the budget ends (`Date.now()` milliseconds). A partial step stops early enough to write. */
  budgetEndsAt: number;
  /** The clock the budget runs on; the real clock when absent. */
  clock?: SurfaceClock;
}

/**
 * A SELECT of experiment membership rows with every column of the read model's table. Only the
 * core makes one, so a step cannot pass a query of its own.
 */
export type ExperimentMembers = string & { readonly experimentMembers: true };
/** The published experiment membership rows. */
export const publishedExperimentMembers =
  "SELECT * FROM experiment_memberships" as ExperimentMembers;

/**
 * Keeps the core table names out of surface steps. `visibility` names the table of the projects
 * the core's read found visible, or is null when the core's source shows every project's rows.
 */
export function surfaceGenerationRead(
  db: Database,
  memberships: "stage_experiment_memberships" | "experiment_memberships",
  visibility: "stage_visible_projects" | "visible_projects" | null = null
): SurfaceStepContext["generation"] {
  return {
    experimentHosts: () =>
      db
        .query<{ host: string }, []>(`SELECT DISTINCT host FROM ${memberships} ORDER BY host`)
        .all()
        .map(({ host }) => host),
    hasExperimentMembers: () => db.query(`SELECT 1 FROM ${memberships} LIMIT 1`).get() !== null,
    experimentMemberships: () => `SELECT * FROM ${memberships}` as ExperimentMembers,
    visibleProjects: () =>
      visibility === null
        ? null
        : db
            .query<{ project: string }, []>(`SELECT project FROM ${visibility} ORDER BY project`)
            .all()
            .map(({ project }) => project),
  };
}

/**
 * A surface's part of a refresh. It never stops the generation: if it fails or passes the
 * budget, the generation publishes without its write, its tables keep their last good
 * preparation, and the next refresh tries again.
 */
export interface RefreshStep {
  /** The surface that owns the step. Steps with one name are kept or dropped together. */
  surface: string;
  /** Publishes only with the Pulls credits it used while preparing. */
  needsPullCredits?: true;
  /**
   * Set to false when the surface's data comes from neither the store nor the core's store data,
   * so the store's replica status says nothing about it. Then a stored read that the replica check
   * has not verified does not reset its checkpoint, the surface keeps no pending store source, and
   * at each publication with a replica check its stored read, when it has one and no unverified
   * history, counts as verified. The record qualifies: its data is MLflow's readings, and the
   * core's memberships only choose which experiments are read. A surface needs no replica only
   * when every one of its steps sets this.
   */
  needsStoreReplica?: false;
  /**
   * Reads what the surface needs. `signal` aborts when the refresh stops or when the step passes
   * the budget; let the abort throw. The returned write runs in the publish transaction, in a
   * savepoint of its own: it writes only the surface's own tables, synchronously.
   */
  prepare(
    cut: ReadCut,
    signal: AbortSignal,
    context: SurfaceStepContext
  ): Promise<WriteGeneration | PartialWrite | ReceiptOnlyWrite>;
  /** Encodes a shared preparation or write deadline in the surface's failure receipt. */
  timeoutReceipt?(reason: string): SurfacePreparationError;
  /**
   * Extends a partial checkpoint during the writer's wait using the published cut.
   * Pass `signal` to each short read and let an abort throw.
   * The synchronous write owns only the surface's tables. Return null when no part is ready.
   */
  prepareHistory?(
    cut: ReadCut,
    signal: AbortSignal,
    context: SurfaceStepContext
  ): Promise<WriteGeneration | HistoryPart | null>;
  /** Called after each kept write commits, including history parts within one generation. */
  published?(generation: string): void;
}

/** True when no step of a surface needs the store's replica. */
const needsNoReplica = (steps: readonly RefreshStep[]) =>
  steps.every((step) => step.needsStoreReplica === false);

/**
 * The time a surface's preparation and write may take together, from the start of the surface
 * phase.
 * A write larger than this goes in parts (`PartialWrite`), newest first.
 */
export const surfaceStepBudgetMs = 60_000;

const replicaFailurePrefix = "the replica check reported ";

/** Plain words for why a read failed. */
export function readFailureCause(error: unknown) {
  if (error instanceof ReplicaCutError) return `${replicaFailurePrefix}${error.reason}`;
  if (
    error instanceof HostCoverageError &&
    error.hosts.some(({ status }) => status === "open_load")
  )
    return openLoadReason;
  if (error instanceof StoreUnavailableError) return "the store did not answer";
  if (error instanceof StoreIncompleteError) return `the store's ${recoveryFailureSummary(error)}`;
  if (error instanceof StoreResponseError) {
    if (error.clickHouseCode === 241)
      return "the store refused the read because it ran out of memory (ClickHouse 241)";
    return error.clickHouseCode === undefined
      ? `the store refused the read (HTTP ${error.status})`
      : `the store refused the read (ClickHouse ${error.clickHouseCode})`;
  }
  if (
    error instanceof StoreAnswerError ||
    (error instanceof Error && error.message.startsWith("The activity store returned"))
  )
    return "the store's answer could not be read";
  return "the read failed";
}

/** A step's result the core cannot use, such as a checkpoint that is not a whole millisecond. */
class StepResultError extends Error {}

/** A surface's safe explanation and the value to keep with the last good preparation. */
export class SurfacePreparationError extends Error {
  constructor(
    reason: string,
    readonly receipt: string = reason
  ) {
    super(reason);
  }
}

/** The clock of a refresh's surface budget: its time and the signals that end a wait on it. */
export interface SurfaceClock {
  /** Milliseconds, as `Date.now()` gives them. */
  now(): number;
  /** A signal that aborts once `ms` of this clock's time have passed. */
  timeout(ms: number): AbortSignal;
}

export const realClock: SurfaceClock = {
  now: () => Date.now(),
  timeout: (ms) => AbortSignal.timeout(ms),
};

const tookTooLong = (budgetMs: number) =>
  `its refresh took longer than ${budgetMs < 1_000 ? `${budgetMs} ms` : `${Math.round(budgetMs / 1_000)} s`}`;

function timedOut(steps: readonly RefreshStep[], budgetMs: number): SurfacePreparationError {
  const reason = tookTooLong(budgetMs);
  const owner = steps.find((step) => step.timeoutReceipt !== undefined);
  return owner?.timeoutReceipt?.(reason) ?? new SurfacePreparationError(reason);
}

export function surfacePreparation(db: Database, surface: string): SurfacePreparation | null {
  const preparation = db
    .query<SurfacePreparation, [string]>(
      `SELECT generation_id AS generation, observed_at AS observedAt,
        complete_from AS completeFrom, failed_at AS failedAt, reason
      FROM surface_preparations WHERE surface = ?`
    )
    .get(surface);
  if (preparation?.completeFrom == null) return preparation;
  if (!db.query("SELECT 1 FROM sqlite_schema WHERE name = 'surface_history_status'").get())
    return preparation;
  const failure = db
    .query<{ reason: string }, [string, string, string]>(
      `SELECT reason FROM surface_history_status WHERE surface = ?
       AND (failed_waits >= 3 OR reason LIKE ? OR reason = ?) AND reason IS NOT NULL`
    )
    .get(surface, `${replicaFailurePrefix}%`, openLoadReason);
  return failure ? { ...preparation, historyError: failure.reason } : preparation;
}

type Prepared =
  | {
      surface: string;
      steps: readonly RefreshStep[];
      writes: WriteGeneration[];
      completeFrom: number | null;
      historyAdvanced: boolean;
      receiptOnly: boolean;
      replacesHistory: boolean;
      provedHistorySources: readonly string[];
      replacesCheckpoint: boolean;
      preparedMs: number;
      needsPullCredits: boolean;
    }
  | { surface: string; steps: readonly RefreshStep[]; reason: string; refusal?: HostCoverageError };

/**
 * Prepares surfaces within the same budget. Steps that use new Pulls credits can await them
 * while the rest of preparation continues. Only an abort of `signal` throws.
 */
export async function prepareSurfaces(
  db: Database,
  generation: SurfaceStepContext["generation"],
  steps: readonly RefreshStep[],
  cut: ReadCut,
  signal: AbortSignal,
  budgetMs: number,
  unavailableAtStart: ReadonlySet<string> | null = null,
  inheritedReplicaReads = false,
  clock: SurfaceClock = realClock
): Promise<Prepared[]> {
  if (steps.length === 0) return [];
  const bySurface = new Map<string, RefreshStep[]>();
  for (const step of steps) {
    const list = bySurface.get(step.surface);
    if (list) list.push(step);
    else bySurface.set(step.surface, [step]);
  }
  const started = clock.now();
  const budgetEndsAt = started + budgetMs;
  const budget = clock.timeout(budgetMs);
  const stepSignal = AbortSignal.any([signal, budget]);
  // A step that ignores its signal is not waited for past the budget.
  const stopped = new Promise<never>((_, reject) => {
    if (stepSignal.aborted) reject(stepSignal.reason);
    else stepSignal.addEventListener("abort", () => reject(stepSignal.reason), { once: true });
  });
  stopped.catch(() => undefined);
  const reads = db.query<{ generation: string }, [string]>(
    `SELECT generation_id AS generation FROM surface_replica_reads
     WHERE surface = ?1 AND NOT EXISTS (SELECT 1 FROM surface_history_unverified WHERE surface = ?1)`
  );
  const lasts = new Map(
    [...bySurface].map(([name, list]) => {
      const last = surfacePreparation(db, name);
      const resetCheckpoint =
        unavailableAtStart !== null &&
        last?.generation != null &&
        !needsNoReplica(list) &&
        (inheritedReplicaReads ||
          reads.get(name)?.generation !== last.generation ||
          replicaSourcesToRetry(db, name).some((source) => !unavailableAtStart.has(source)));
      const blockedHistorySources =
        unavailableAtStart?.size && last?.generation != null && name === pullsSurface
          ? historyReplicaSources(db, name).filter((source) => unavailableAtStart.has(source))
          : [];
      return [
        name,
        { last: resetCheckpoint ? null : last, resetCheckpoint, blockedHistorySources },
      ];
    })
  );
  const pullCredits =
    bySurface.has(pullsSurface) && steps.some((step) => step.needsPullCredits)
      ? Promise.withResolvers<readonly MergedPullCredit[]>()
      : undefined;
  void pullCredits?.promise.catch(() => undefined);
  db.run("PRAGMA query_only = ON");
  try {
    return await Promise.all(
      [...bySurface].map(async ([surface, list]): Promise<Prepared> => {
        const needsPullCredits =
          pullCredits !== undefined && list.some((step) => step.needsPullCredits);
        const producesPullCredits = surface === pullsSurface;
        const context = {
          db,
          generation,
          last: null,
          ...lasts.get(surface),
          budgetEndsAt,
          clock,
          pullCredits: needsPullCredits ? pullCredits.promise : undefined,
          preparePullCredits: producesPullCredits ? pullCredits?.resolve : undefined,
        };
        // The steps of one surface are kept or dropped together, so one that fails stops the rest.
        const local = new AbortController();
        const surfaceSignal = AbortSignal.any([stepSignal, local.signal]);
        try {
          const results = await Promise.race([
            Promise.all(
              list.map((step) =>
                Promise.resolve()
                  .then(() => step.prepare(cut, surfaceSignal, context))
                  .catch((error: unknown) => {
                    local.abort(error);
                    throw error;
                  })
              )
            ),
            stopped,
          ]);
          const fillsHistory = list.some((step) => step.prepareHistory);
          const previousCompleteFrom = fillsHistory ? (context.last?.completeFrom ?? null) : null;
          let completeFrom: number | null = null;
          let receiptOnly = false;
          let replacesHistory = false;
          const provedHistorySources: string[] = [];
          const writes = results.map((result) => {
            if (typeof result === "function") return result;
            if ("receiptOnly" in result) {
              receiptOnly = true;
              return result.write;
            }
            replacesHistory ||= result.replacesHistory === true;
            if (result.replacesHistory && result.provedHistorySources)
              provedHistorySources.push(...result.provedHistorySources);
            if (!Number.isSafeInteger(result.completeFrom))
              throw new StepResultError("its step returned a checkpoint that is not a time");
            const from =
              previousCompleteFrom !== null && result.invalidates !== true
                ? Math.min(previousCompleteFrom, result.completeFrom)
                : result.completeFrom;
            completeFrom = Math.max(completeFrom ?? from, from);
            return result.write;
          });
          completeFrom ??= previousCompleteFrom;
          if (fillsHistory && completeFrom !== null && completeFrom <= cut.from)
            completeFrom = null;
          return {
            surface,
            steps: list,
            writes,
            completeFrom,
            needsPullCredits,
            receiptOnly,
            replacesHistory,
            provedHistorySources,
            replacesCheckpoint: context.last?.generation == null || replacesHistory,
            historyAdvanced:
              previousCompleteFrom !== null &&
              completeFrom !== null &&
              completeFrom < previousCompleteFrom,
            preparedMs: clock.now() - started,
          };
        } catch (error) {
          signal.throwIfAborted();
          const failure = budget.aborted
            ? timedOut(list, budgetMs)
            : error instanceof SurfacePreparationError
              ? error
              : new SurfacePreparationError(
                  error instanceof StepResultError
                    ? error.message
                    : `its refresh failed: ${readFailureCause(error)}`
                );
          console.error(
            `Activity could not prepare the ${surface} surface: ${failure.message}.`,
            error
          );
          return {
            surface,
            steps: list,
            reason: failure.receipt,
            refusal: !budget.aborted && error instanceof HostCoverageError ? error : undefined,
          };
        } finally {
          if (producesPullCredits) pullCredits?.reject(new StepResultError(pullCreditsNotPrepared));
        }
      })
    );
  } finally {
    db.run("PRAGMA query_only = OFF");
  }
}

/**
 * Writes each prepared surface in a savepoint of its own, inside the publish transaction, and
 * records its state. A write that throws, or that ends past the budget, is rolled back. Returns
 * the surfaces whose writes were kept.
 */
export function writeSurfaces(
  db: Database,
  prepared: readonly Prepared[],
  generation: string,
  observedAt: number,
  budgetMs: number,
  unavailable: ReadonlySet<string> | null = null,
  clock: SurfaceClock = realClock
) {
  const keep = db.query(`INSERT INTO surface_preparations VALUES (?1, ?2, ?3, ?4, NULL, NULL)
    ON CONFLICT (surface) DO UPDATE SET generation_id = ?2, observed_at = ?3, complete_from = ?4,
      failed_at = NULL, reason = NULL`);
  const fail = db.query(`INSERT INTO surface_preparations VALUES (?1, NULL, NULL, NULL, ?2, ?3)
    ON CONFLICT (surface) DO UPDATE SET failed_at = coalesce(failed_at, ?2), reason = ?3`);
  const kept: RefreshStep[] = [];
  const ordered = [...prepared].sort((a, b) => (a.surface < b.surface ? -1 : 1));
  const dependentIndex = ordered.findIndex((item) => !("reason" in item) && item.needsPullCredits);
  const pullIndex = ordered.findIndex((item) => item.surface === pullsSurface);
  if (dependentIndex >= 0 && pullIndex > dependentIndex)
    ordered.splice(dependentIndex, 0, ...ordered.splice(pullIndex, 1));
  let publishedPulls = false;
  for (const item of ordered) {
    if ("reason" in item) {
      fail.run(item.surface, observedAt, item.reason);
      if (item.surface === "experiment" && item.refusal?.range)
        recordExperimentRefusal(
          db,
          "foreground",
          surfacePreparation(db, item.surface),
          item.refusal,
          item.refusal.range
        );
      continue;
    }
    if (item.needsPullCredits && !publishedPulls) {
      fail.run(item.surface, observedAt, pullCreditsNotPublished);
      continue;
    }
    const started = clock.now();
    let reason: string | null = null;
    db.run("SAVEPOINT surface_step");
    try {
      for (const write of item.writes)
        if (write(db, generation) !== undefined)
          throw new Error("A refresh step must write synchronously.");
      if (item.preparedMs + (clock.now() - started) > budgetMs)
        reason = timedOut(item.steps, budgetMs).receipt;
      // The state is written in the savepoint too, so a failure here also rolls the write back.
      else if (!item.receiptOnly) {
        keep.run(item.surface, generation, observedAt, item.completeFrom);
        if (item.replacesHistory)
          db.run("DELETE FROM surface_history_unverified WHERE surface = ?", [item.surface]);
        if (unavailable !== null) {
          db.run(
            `INSERT OR REPLACE INTO surface_replica_reads
             SELECT ?1, ?2 WHERE NOT EXISTS (SELECT 1 FROM surface_history_unverified WHERE surface = ?1)`,
            [item.surface, generation]
          );
          publishReplicaRead(db, item.surface, unavailable, item.replacesCheckpoint);
          if (item.replacesHistory)
            db.run(
              `DELETE FROM replica_coverage_notices WHERE surface = ?
               AND (source NOT IN (SELECT value FROM json_each(?)) OR
                    source IN (SELECT value FROM json_each(?)))`,
              [
                item.surface,
                JSON.stringify([...unavailable]),
                JSON.stringify(item.provedHistorySources),
              ]
            );
        }
        if (item.completeFrom === null && item.steps.some((step) => step.prepareHistory))
          db.run("DELETE FROM surface_history_status WHERE surface = ?", [item.surface]);
        else if (item.historyAdvanced)
          db.run(
            "UPDATE surface_history_status SET failed_waits = 0, last_failed_at = NULL, reason = NULL WHERE surface = ?",
            [item.surface]
          );
      }
    } catch (error) {
      // SQLite can roll back the whole transaction on its own (a full disk or temporary store,
      // SQLITE_FULL, for one): then no savepoint is left to return to and nothing can publish,
      // so the publish fails with SQLite's own cause, not one surface's.
      if (!db.inTransaction) throw error;
      const code = error instanceof SQLiteError && error.code ? ` (${error.code})` : "";
      reason = `its write failed${code}`;
      console.error(`Activity could not write the ${item.surface} surface.`, error);
    }
    if (reason === null) {
      db.run("RELEASE surface_step");
      if (item.receiptOnly) continue;
      kept.push(...item.steps);
      if (item.surface === pullsSurface) publishedPulls = true;
    } else {
      db.run("ROLLBACK TO surface_step");
      db.run("RELEASE surface_step");
      fail.run(item.surface, observedAt, reason);
    }
  }
  // A surface that needs no replica holds no pending store source, and its stored read, kept or
  // not, is verified when it has one and no unverified history; this also clears what an earlier
  // writer or migration saved for it.
  if (unavailable !== null)
    for (const item of ordered)
      if (needsNoReplica(item.steps)) {
        db.run("DELETE FROM replica_pending_reads WHERE surface = ?", [item.surface]);
        db.run(
          `INSERT OR REPLACE INTO surface_replica_reads
           SELECT surface, generation_id FROM surface_preparations
           WHERE surface = ?1 AND generation_id IS NOT NULL
             AND NOT EXISTS (SELECT 1 FROM surface_history_unverified WHERE surface = ?1)`,
          [item.surface]
        );
      }
  return kept;
}

/** Tells the kept steps that their write committed; a callback that throws is only logged. */
export function announcePublished(kept: readonly RefreshStep[], generation: string) {
  for (const step of kept) {
    try {
      step.published?.(generation);
    } catch (error) {
      console.error(`Activity's ${step.surface} surface failed after its publish.`, error);
    }
  }
}
