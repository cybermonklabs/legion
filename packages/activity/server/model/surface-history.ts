import type { Database } from "bun:sqlite";
import type { ReadCut } from "../sources/types";
import { type Generation, openReadModel, type ReadModel } from "./index";
import {
  announcePublished,
  type HistoryWrite,
  type RefreshStep,
  readFailureCause,
  type SurfacePreparation,
  surfacePreparation,
} from "./surface-steps";

export const surfaceHistoryReserveMs = 20_000;

type Writer = Pick<ReadModel, "current" | "db">;

const timeoutReason = "the history read reached the next refresh";
const noProgress = "no earlier part was ready";

function publishHistory(
  model: Writer,
  generation: Generation,
  surface: string,
  before: SurfacePreparation | null,
  result: HistoryWrite,
  signal: AbortSignal,
  budgetEndsAt: number
) {
  const repair = typeof result !== "function" && "repair" in result;
  const tuningOnly = repair && result.progressed === false;
  const write = typeof result === "function" ? result : repair ? result.repair : result.write;
  const previousCompleteFrom = before?.completeFrom ?? null;
  const completeFrom =
    typeof result === "function" ? null : repair ? previousCompleteFrom : result.completeFrom;
  const adopting = before?.generation !== generation.id;
  return model.db
    .transaction(() => {
      const current = surfacePreparation(model.db, surface);
      if (
        model.current()?.id !== generation.id ||
        current?.generation !== before?.generation ||
        current?.completeFrom !== before?.completeFrom ||
        current?.observedAt !== before?.observedAt
      )
        return false;
      if (
        !repair &&
        completeFrom !== null &&
        (!Number.isSafeInteger(completeFrom) ||
          (previousCompleteFrom === null
            ? before?.generation != null
            : completeFrom >= previousCompleteFrom))
      )
        throw new Error("A history checkpoint must move earlier or complete.");
      signal.throwIfAborted();
      if (Date.now() >= budgetEndsAt) return false;
      if (write(model.db, generation.id) !== undefined)
        throw new Error("A history step must write synchronously.");
      if (!tuningOnly) {
        if (adopting)
          model.db.run(
            `INSERT INTO surface_preparations VALUES (?1, ?2, ?3, ?4, NULL, NULL)
            ON CONFLICT (surface) DO UPDATE SET generation_id = ?2, observed_at = ?3,
              complete_from = ?4, failed_at = NULL, reason = NULL`,
            [surface, generation.id, generation.observedAt, completeFrom]
          );
        else if (!repair)
          model.db.run("UPDATE surface_preparations SET complete_from = ? WHERE surface = ?", [
            completeFrom,
            surface,
          ]);
        model.db.run(
          "UPDATE surface_history_status SET failed_waits = 0, last_failed_at = NULL, reason = NULL WHERE surface = ?",
          [surface]
        );
      }
      signal.throwIfAborted();
      if (Date.now() >= budgetEndsAt) throw new Error("The history write passed its budget.");
      return tuningOnly ? "tuned" : "published";
    })
    .immediate();
}

function saveTurn(db: Database, surface: string, startedAt: number, reason: string | null) {
  db.run(
    `INSERT INTO surface_history_status VALUES (?1, ?2, ?3, ?4, ?5)
    ON CONFLICT (surface) DO UPDATE SET
      last_attempt_at = excluded.last_attempt_at,
      failed_waits = CASE WHEN excluded.failed_waits = 0 THEN 0 ELSE failed_waits + 1 END,
      last_failed_at = excluded.last_failed_at, reason = excluded.reason`,
    [surface, startedAt, reason === null ? 0 : 1, reason === null ? null : Date.now(), reason]
  );
}

/** Extends and repairs surfaces during the wait before the next core refresh. */
export async function fillSurfaceHistory(
  model: Writer,
  path: string,
  refreshSteps: () => readonly RefreshStep[],
  budgetEndsAt: number,
  signal: AbortSignal
) {
  const generation = model.current();
  const remaining = budgetEndsAt - Date.now();
  if (!generation || remaining < 1 || signal.aborted) return;
  const steps = refreshSteps();
  if (!steps.some((step) => step.prepareHistory)) return;
  const lastAttempt = model.db.query<{ lastAttempt: number | null }, [string]>(
    "SELECT last_attempt_at AS lastAttempt FROM surface_history_status WHERE surface = ?"
  );
  const canFill = (step: RefreshStep, preparation: SurfacePreparation | null) => {
    if (preparation?.generation !== generation.id) return step.recoverHistory === true;
    return preparation.completeFrom !== null || step.hasHistoryRepairs?.(model.db, generation.id);
  };
  const eligible = steps.flatMap((step) =>
    step.prepareHistory && canFill(step, surfacePreparation(model.db, step.surface))
      ? [
          {
            step,
            prepare: step.prepareHistory.bind(step),
            previousAttempt: lastAttempt.get(step.surface)?.lastAttempt ?? null,
          },
        ]
      : []
  );
  if (!eligible.length) return;
  eligible.sort((a, b) => (a.previousAttempt ?? -1) - (b.previousAttempt ?? -1));
  const reader = openReadModel(path, { preload: false });
  const deadline = AbortSignal.timeout(Math.max(1, budgetEndsAt - Date.now()));
  const stop = AbortSignal.any([signal, deadline]);
  const { promise: stopped, reject } = Promise.withResolvers<never>();
  stopped.catch(() => undefined);
  const abort = () => reject(stop.reason);
  stop.addEventListener("abort", abort, { once: true });
  const cut: ReadCut = {
    from: generation.from,
    to: generation.to,
    observedAt: generation.observedAt,
    previous: null,
  };
  try {
    for (const [index, { step, prepare }] of eligible.entries()) {
      const startedAt = Date.now();
      if (stop.aborted || startedAt >= budgetEndsAt || model.current()?.id !== generation.id) break;
      let progressed = false;
      let completed = false;
      let reason = noProgress;
      while (!stop.aborted && Date.now() < budgetEndsAt && model.current()?.id === generation.id) {
        const last = surfacePreparation(model.db, step.surface);
        if (!canFill(step, last)) {
          completed = progressed;
          break;
        }
        let ready: HistoryWrite | null;
        try {
          ready = await Promise.race([
            prepare(cut, stop, {
              db: reader.db,
              last: last && { ...last },
              budgetEndsAt,
              historyGeneration: generation.id,
            }),
            stopped,
          ]);
        } catch (error) {
          reason = deadline.aborted ? timeoutReason : readFailureCause(error);
          if (!stop.aborted)
            console.error(`Activity could not prepare ${step.surface} history.`, error);
          break;
        }
        if (stop.aborted || Date.now() >= budgetEndsAt) {
          reason = timeoutReason;
          break;
        }
        if (ready === null) break;
        try {
          const published = publishHistory(
            model,
            generation,
            step.surface,
            last,
            ready,
            stop,
            budgetEndsAt
          );
          if (!published) {
            reason =
              Date.now() >= budgetEndsAt
                ? timeoutReason
                : "its prepared checkpoint changed before it could publish";
            break;
          }
          if (published === "tuned") break;
        } catch (error) {
          reason = Date.now() >= budgetEndsAt ? timeoutReason : "its history write failed";
          console.error(`Activity could not write ${step.surface} history.`, error);
          break;
        }
        progressed = true;
        announcePublished([step], generation.id);
      }
      if (index === 0 && !signal.aborted && model.current()?.id === generation.id)
        saveTurn(model.db, step.surface, startedAt, progressed ? null : reason);
      if (!completed) break;
    }
  } finally {
    stop.removeEventListener("abort", abort);
    reader.close();
  }
}
