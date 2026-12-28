import { type Database, SQLiteError } from "bun:sqlite";
import { replicaStatusUnavailable } from "../../shared/contract";
import { ReplicaCutError } from "../sources/replica";
import { StoreResponseError, StoreUnavailableError } from "../sources/store";
import type { ReadCut } from "../sources/types";

export type WriteGeneration = (db: Database, generation: string) => undefined;

/**
 * A write that leaves earlier data for later. Data is complete from `completeFrom` to the cut's
 * end. The surface's own rows and the checkpoint publish together.
 */
export interface PartialWrite {
  write: WriteGeneration;
  completeFrom: number;
  /** An opted-in foreground write sets this to retract coverage from its previous checkpoint. */
  invalidates?: true;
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
  /** Plain words for the last failure. */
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
     * The projects whose Dispatch rows the store shows at this refresh, as the core's read found
     * them; null or absent when the core's source shows every project's rows. A step that keeps
     * Dispatch rows across refreshes keeps them only while `keepsVisibleRows` holds for this set.
     */
    visibleProjects?(): readonly string[] | null;
  };
  /** The surface's last good preparation, or null if it has none. */
  last: SurfacePreparation | null;
  /** A stored read without the current replica checks cannot serve as an incremental base. */
  resetCheckpoint?: boolean;
  /** When the budget ends (`Date.now()` milliseconds). A partial step stops early enough to write. */
  budgetEndsAt: number;
}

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
  /**
   * Reads what the surface needs. `signal` aborts when the refresh stops or when the step passes
   * the budget; let the abort throw. The returned write runs in the publish transaction, in a
   * savepoint of its own: it writes only the surface's own tables, synchronously.
   */
  prepare(
    cut: ReadCut,
    signal: AbortSignal,
    context: SurfaceStepContext
  ): Promise<WriteGeneration | PartialWrite>;
  /**
   * Extends a partial checkpoint during the writer's wait using the published cut.
   * Pass `signal` to each short read and let an abort throw.
   * Return a synchronous write that finishes within a few seconds, or null if no part is ready.
   */
  prepareHistory?(
    cut: ReadCut,
    signal: AbortSignal,
    context: SurfaceStepContext
  ): Promise<WriteGeneration | PartialWrite | null>;
  /** Called after each kept write commits, including history parts within one generation. */
  published?(generation: string): void;
}

/**
 * The time a surface's preparation and write may take together, from the start of the surface
 * phase. On an 8-day read model the steps measured 13.5 s (Change effect), 14.4 s (issue time)
 * and 27.4 s (the Timeline's write), and on one with 173,288 members 20 to 23 s (the Timeline's).
 * A write larger than this goes in parts (`PartialWrite`), newest first.
 */
export const surfaceStepBudgetMs = 60_000;

const replicaFailurePrefix = "the replica check reported ";

/** Commits history coverage in the same transaction as a provisional fill. */
export function keepUnknownReplicaCoverage(db: Database, sources: readonly string[]) {
  if (sources.length === 0) return;
  const insert = db.query(`INSERT INTO coverage (source, state, detail)
    SELECT ?1, 'unknown', ?2 WHERE NOT EXISTS (
      SELECT 1 FROM coverage WHERE source = ?1 AND detail = ?2
    )`);
  for (const source of sources) insert.run(source, replicaStatusUnavailable);
  db.run("UPDATE generation SET replica_proof_generation_id = NULL");
}

/** Plain words for why a read failed. */
export function readFailureCause(error: unknown) {
  if (error instanceof ReplicaCutError) return `${replicaFailurePrefix}${error.reason}`;
  if (error instanceof StoreUnavailableError) return "the store did not answer";
  if (error instanceof StoreResponseError) {
    if (error.clickHouseCode === 241)
      return "the store refused the read because it ran out of memory (ClickHouse 241)";
    return error.clickHouseCode === undefined
      ? `the store refused the read (HTTP ${error.status})`
      : `the store refused the read (ClickHouse ${error.clickHouseCode})`;
  }
  if (error instanceof Error && error.message.startsWith("The activity store returned"))
    return "the store's answer could not be read";
  return "the read failed";
}

/** A step's result the core cannot use, such as a checkpoint that is not a whole millisecond. */
class StepResultError extends Error {}

const tookTooLong = (budgetMs: number) =>
  `its refresh took longer than ${budgetMs < 1_000 ? `${budgetMs} ms` : `${Math.round(budgetMs / 1_000)} s`}`;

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
    .query<{ reason: string }, [string, string]>(
      `SELECT reason FROM surface_history_status WHERE surface = ?
       AND (failed_waits >= 3 OR reason LIKE ?) AND reason IS NOT NULL`
    )
    .get(surface, `${replicaFailurePrefix}%`);
  return failure ? { ...preparation, historyError: failure.reason } : preparation;
}

type Prepared =
  | {
      surface: string;
      steps: readonly RefreshStep[];
      writes: WriteGeneration[];
      completeFrom: number | null;
      historyAdvanced: boolean;
      preparedMs: number;
    }
  | { surface: string; steps: readonly RefreshStep[]; reason: string };

/**
 * Prepares every surface at the same time, each within the budget, counted from now. Only an
 * abort of `signal` (the refresh stopping) throws; a surface that fails is returned with its reason.
 */
export async function prepareSurfaces(
  db: Database,
  generation: SurfaceStepContext["generation"],
  steps: readonly RefreshStep[],
  cut: ReadCut,
  signal: AbortSignal,
  budgetMs: number,
  replicaChecked = false
): Promise<Prepared[]> {
  if (steps.length === 0) return [];
  const bySurface = new Map<string, RefreshStep[]>();
  for (const step of steps) {
    const list = bySurface.get(step.surface);
    if (list) list.push(step);
    else bySurface.set(step.surface, [step]);
  }
  const started = performance.now();
  const budgetEndsAt = Date.now() + budgetMs;
  const budget = AbortSignal.timeout(budgetMs);
  const stepSignal = AbortSignal.any([signal, budget]);
  // A step that ignores its signal is not waited for past the budget.
  const stopped = new Promise<never>((_, reject) => {
    if (stepSignal.aborted) reject(stepSignal.reason);
    else stepSignal.addEventListener("abort", () => reject(stepSignal.reason), { once: true });
  });
  stopped.catch(() => undefined);
  const reads = db.query<{ generation: string }, [string]>(
    "SELECT generation_id AS generation FROM surface_replica_reads WHERE surface = ?"
  );
  const lasts = new Map(
    [...bySurface.keys()].map((name) => {
      const last = surfacePreparation(db, name);
      const resetCheckpoint =
        replicaChecked &&
        last?.generation != null &&
        reads.get(name)?.generation !== last.generation;
      return [name, { last: resetCheckpoint ? null : last, resetCheckpoint }];
    })
  );
  db.run("PRAGMA query_only = ON");
  try {
    return await Promise.all(
      [...bySurface].map(async ([surface, list]): Promise<Prepared> => {
        const context = { db, generation, last: null, ...lasts.get(surface), budgetEndsAt };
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
          const writes = results.map((result) => {
            if (typeof result === "function") return result;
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
            historyAdvanced:
              previousCompleteFrom !== null &&
              completeFrom !== null &&
              completeFrom < previousCompleteFrom,
            preparedMs: performance.now() - started,
          };
        } catch (error) {
          signal.throwIfAborted();
          const reason = budget.aborted
            ? tookTooLong(budgetMs)
            : error instanceof StepResultError
              ? error.message
              : `its refresh failed: ${readFailureCause(error)}`;
          console.error(`Activity could not prepare the ${surface} surface: ${reason}.`, error);
          return { surface, steps: list, reason };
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
  replicaChecked = false
) {
  const keep = db.query(`INSERT INTO surface_preparations VALUES (?1, ?2, ?3, ?4, NULL, NULL)
    ON CONFLICT (surface) DO UPDATE SET generation_id = ?2, observed_at = ?3, complete_from = ?4,
      failed_at = NULL, reason = NULL`);
  const fail = db.query(`INSERT INTO surface_preparations VALUES (?1, NULL, NULL, NULL, ?2, ?3)
    ON CONFLICT (surface) DO UPDATE SET failed_at = coalesce(failed_at, ?2), reason = ?3`);
  const kept: RefreshStep[] = [];
  for (const item of [...prepared].sort((a, b) => (a.surface < b.surface ? -1 : 1))) {
    if ("reason" in item) {
      fail.run(item.surface, observedAt, item.reason);
      continue;
    }
    const started = performance.now();
    let reason: string | null = null;
    db.run("SAVEPOINT surface_step");
    try {
      for (const write of item.writes)
        if (write(db, generation) !== undefined)
          throw new Error("A refresh step must write synchronously.");
      if (item.preparedMs + (performance.now() - started) > budgetMs)
        reason = tookTooLong(budgetMs);
      // The state is written in the savepoint too, so a failure here also rolls the write back.
      else {
        keep.run(item.surface, generation, observedAt, item.completeFrom);
        if (replicaChecked)
          db.run(`INSERT OR REPLACE INTO surface_replica_reads VALUES (?, ?)`, [
            item.surface,
            generation,
          ]);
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
      kept.push(...item.steps);
    } else {
      db.run("ROLLBACK TO surface_step");
      db.run("RELEASE surface_step");
      fail.run(item.surface, observedAt, reason);
    }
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
