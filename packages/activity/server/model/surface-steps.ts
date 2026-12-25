import { type Database, SQLiteError } from "bun:sqlite";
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

/** A part that extends the checkpoint, a write that completes it, or a repair that leaves it in place. */
export type HistoryWrite =
  | WriteGeneration
  | PartialWrite
  | { repair: WriteGeneration; progressed?: false };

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

/** Session keys for the candidate core generation and its incremental predecessor. */
export interface RefreshInputs {
  allSessions: readonly (readonly [host: string, sessionId: string])[];
  changedSessions: readonly (readonly [host: string, sessionId: string])[];
  previousGeneration: string | null;
  previousTo: number | null;
}

export interface SurfaceStepContext {
  /** The read model. The core sets `PRAGMA query_only` while steps prepare: read your own tables. */
  db: Database;
  /** The surface's last preparation and failure, or null if neither is recorded. */
  last: SurfacePreparation | null;
  /** When the budget ends (`Date.now()` milliseconds). A partial step stops early enough to write. */
  budgetEndsAt: number;
  /** The core generation whose published cut `prepareHistory` reads. */
  historyGeneration?: string;
  /** For a divided history turn, the work admitted before this callback's deadline. */
  historyPhase?: "repairs" | "earlier";
  /** Candidate membership and change keys. Native recovery uses the surface's own observation. */
  inputs?: RefreshInputs;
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
   * Lets `prepareHistory` recover a stale or missing preparation using the current core.
   * The write must make its rows safe to join to that core and report pending work or gaps while
   * coverage is partial.
   */
  recoverHistory?: true;
  /**
   * Extends or repairs the surface during the writer's wait using the published cut.
   * Pass `signal` to each short read and let an abort throw.
   * `context.last` can be stale or null when `recoverHistory` is set.
   * Return a synchronous write that finishes within a few seconds, or null if no work is ready.
   * Set `progressed: false` for a write that only adjusts the next attempt's read size.
   */
  prepareHistory?(
    cut: ReadCut,
    signal: AbortSignal,
    context: SurfaceStepContext
  ): Promise<HistoryWrite | null>;
  /** Reads the committed queue for repairs to this generation, including when coverage is complete. */
  hasHistoryRepairs?(db: Database, generation: string): boolean;
  /** Reports missing older ranges so repairs and earlier history can share one idle turn. */
  hasEarlierHistory?(db: Database, cut: ReadCut, last: SurfacePreparation | null): boolean;
  /** Called after each kept write commits, including history parts and repairs within one generation. */
  published?(generation: string): void;
}

/**
 * The time a surface's preparation and write may take together, from the start of the surface
 * phase. On an 8-day read model the steps measured 13.5 s (Change effect), 14.4 s (issue time)
 * and 27.4 s (the Timeline's write); a first fill larger than this goes in parts (`PartialWrite`).
 */
export const surfaceStepBudgetMs = 60_000;

/** Plain words for why a read failed. */
export function readFailureCause(error: unknown) {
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
    .query<{ reason: string }, [string]>(
      "SELECT reason FROM surface_history_status WHERE surface = ? AND failed_waits >= 3 AND reason IS NOT NULL"
    )
    .get(surface);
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
  steps: readonly RefreshStep[],
  cut: ReadCut,
  signal: AbortSignal,
  budgetMs: number,
  inputs?: RefreshInputs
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
  const lasts = new Map([...bySurface.keys()].map((name) => [name, surfacePreparation(db, name)]));
  db.run("PRAGMA query_only = ON");
  try {
    return await Promise.all(
      [...bySurface].map(async ([surface, list]): Promise<Prepared> => {
        const context: SurfaceStepContext = {
          db,
          last: lasts.get(surface) ?? null,
          budgetEndsAt,
          ...(inputs === undefined ? {} : { inputs }),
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
  budgetMs: number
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
        const complete =
          item.completeFrom === null
            ? item.steps.find((step) => step.prepareHistory !== undefined)
            : undefined;
        if (complete && !complete.hasHistoryRepairs)
          db.run("DELETE FROM surface_history_status WHERE surface = ?", [item.surface]);
        // Repairing surfaces can need another turn after completion. Keep their place in turn order.
        else if (
          item.historyAdvanced ||
          (complete && !complete.hasHistoryRepairs?.(db, generation))
        )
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
