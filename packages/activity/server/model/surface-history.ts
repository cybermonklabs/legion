import type { Database } from "bun:sqlite";
import { replicaStatusUnavailable } from "../../shared/contract";
import { replicaProofStampPrefix } from "../sources/replica";
import { HostCoverageError } from "../sources/store";
import type { ReadCut } from "../sources/types";
import { stampCommit } from "./commit-stamp";
import { recordExperimentRefusal } from "./experiment-refusals";
import { type Generation, openReadModel, type ReadModel } from "./index";
import { uncheckedSurfaceHistory } from "./replica-recovery";
import {
  announcePublished,
  type HistoryPart,
  type RefreshStep,
  readFailureCause,
  type SurfacePreparation,
  surfaceGenerationRead,
  surfacePreparation,
  type WriteGeneration,
} from "./surface-steps";

export const surfaceHistoryReserveMs = 20_000;

type Writer = Pick<ReadModel, "current" | "db">;

const timeoutReason = "the history read reached the next refresh";
const noProgress = "no earlier part was ready";

function keepUnknownReplicaCoverage(db: Database, surface: string, sources: readonly string[]) {
  const insert = db.query(`INSERT INTO coverage (source, state, detail)
    SELECT ?1, 'unknown', ?2 WHERE NOT EXISTS (
      SELECT 1 FROM coverage WHERE source = ?1 AND detail = ?2
    )`);
  const remember = db.query("INSERT OR IGNORE INTO replica_coverage_notices VALUES (?, ?)");
  for (const source of sources) {
    insert.run(source, replicaStatusUnavailable);
    remember.run(surface, source);
  }
  db.run("UPDATE generation SET replica_proof_generation_id = NULL");
}

function publishHistory(
  model: Writer,
  generation: Generation,
  surface: string,
  before: SurfacePreparation,
  { write, completeFrom, keepsFrontier, proof }: HistoryPart,
  signal: AbortSignal,
  budgetEndsAt: number
) {
  return model.db
    .transaction(() => {
      const current = surfacePreparation(model.db, surface);
      if (
        model.current()?.id !== generation.id ||
        current?.generation !== generation.id ||
        current.completeFrom !== before.completeFrom ||
        current.observedAt !== before.observedAt
      )
        return false;
      if (
        completeFrom !== null &&
        (!Number.isSafeInteger(completeFrom) ||
          before.completeFrom === null ||
          completeFrom > before.completeFrom ||
          (completeFrom === before.completeFrom && !keepsFrontier))
      )
        throw new Error("A history checkpoint must move earlier or complete.");
      signal.throwIfAborted();
      if (Date.now() >= budgetEndsAt) return false;
      stampCommit(model.db);
      const unavailable = typeof proof === "object" ? proof.unavailable : [];
      if (unavailable.length > 0) {
        keepUnknownReplicaCoverage(model.db, surface, unavailable);
        return "unavailable" as const;
      }
      const inherited =
        proof === undefined
          ? null
          : model.db
              .query<
                { aggregate: string | null; surfaceGeneration: string | null; unverified: number },
                [string]
              >(`SELECT g.replica_proof_generation_id AS aggregate, r.generation_id AS surfaceGeneration,
                   EXISTS (SELECT 1 FROM surface_history_unverified WHERE surface = ?1) AS unverified
                 FROM generation g LEFT JOIN surface_replica_reads r ON r.surface = ?1`)
              .get(surface);
      if (write(model.db, generation.id) !== undefined)
        throw new Error("A history step must write synchronously.");
      signal.throwIfAborted();
      if (Date.now() >= budgetEndsAt) throw new Error("The history write passed its budget.");
      model.db.run("UPDATE surface_preparations SET complete_from = ? WHERE surface = ?", [
        completeFrom,
        surface,
      ]);
      if (inherited !== null) {
        const matchingSurface =
          inherited.surfaceGeneration === generation.id && !inherited.unverified;
        if (matchingSurface)
          model.db.run("INSERT INTO surface_replica_reads VALUES (?, ?)", [surface, generation.id]);
        if (!inherited.unverified) {
          model.db.run("DELETE FROM surface_history_unverified WHERE surface = ?", [surface]);
          model.db.run("DELETE FROM coverage WHERE source = ? AND detail = ?", [
            `${surface} history`,
            uncheckedSurfaceHistory,
          ]);
          if (
            matchingSurface &&
            inherited.aggregate === `${replicaProofStampPrefix}${generation.id}`
          )
            model.db.run("UPDATE generation SET replica_proof_generation_id = ?", [
              inherited.aggregate,
            ]);
        }
      }
      model.db.run(
        "UPDATE surface_history_status SET failed_waits = 0, last_failed_at = NULL, reason = NULL WHERE surface = ?",
        [surface]
      );
      return true;
    })
    .immediate();
}

function saveTurn(
  db: Database,
  surface: string,
  startedAt: number | null,
  reason: string | null,
  failedWait = reason !== null
) {
  db.run(
    `INSERT INTO surface_history_status VALUES (?1, ?2, ?3, ?4, ?5)
    ON CONFLICT (surface) DO UPDATE SET
      last_attempt_at = coalesce(excluded.last_attempt_at, last_attempt_at),
      failed_waits = CASE WHEN excluded.reason IS NULL THEN 0 ELSE failed_waits + excluded.failed_waits END,
      last_failed_at = excluded.last_failed_at, reason = excluded.reason`,
    [surface, startedAt, Number(failedWait), reason === null ? null : Date.now(), reason]
  );
}

/** Extends already published surfaces during the wait before the next core refresh. */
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
  const currentPartial = (surface: string) => {
    const preparation = surfacePreparation(model.db, surface);
    return preparation?.generation === generation.id && preparation.completeFrom !== null
      ? preparation
      : null;
  };
  const eligible = steps.flatMap((step) =>
    step.prepareHistory && currentPartial(step.surface)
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
  const generationRead = surfaceGenerationRead(reader.db, "experiment_memberships");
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
      let held: { error: HostCoverageError; preparation: SurfacePreparation } | undefined;
      while (!stop.aborted && Date.now() < budgetEndsAt) {
        const last = currentPartial(step.surface);
        if (!last) break;
        let ready: WriteGeneration | HistoryPart | null;
        try {
          ready = await Promise.race([
            prepare(cut, stop, { db: reader.db, generation: generationRead, last, budgetEndsAt }),
            stopped,
          ]);
        } catch (error) {
          reason = deadline.aborted ? timeoutReason : readFailureCause(error);
          if (
            !stop.aborted &&
            step.surface === "experiment" &&
            error instanceof HostCoverageError &&
            error.range
          )
            held = { error, preparation: last };
          if (!stop.aborted)
            console.error(`Activity could not prepare ${step.surface} history.`, error);
          break;
        }
        if (stop.aborted || Date.now() >= budgetEndsAt) {
          reason = timeoutReason;
          break;
        }
        if (ready === null) break;
        const part = typeof ready === "function" ? { write: ready, completeFrom: null } : ready;
        try {
          const result = publishHistory(
            model,
            generation,
            step.surface,
            last,
            part,
            stop,
            budgetEndsAt
          );
          if (result === "unavailable") {
            reason = replicaStatusUnavailable;
            break;
          }
          if (!result) {
            reason =
              Date.now() >= budgetEndsAt
                ? timeoutReason
                : "its prepared checkpoint changed before it could publish";
            break;
          }
        } catch (error) {
          reason = Date.now() >= budgetEndsAt ? timeoutReason : "its history write failed";
          console.error(`Activity could not write ${step.surface} history.`, error);
          break;
        }
        progressed = true;
        announcePublished([step], generation.id);
        if (part.completeFrom === null) {
          completed = true;
          break;
        }
      }
      const refused = reason !== noProgress && reason !== timeoutReason;
      const fullTurn = index === 0;
      if (!signal.aborted && model.current()?.id === generation.id) {
        model.db
          .transaction(() => {
            if (
              held?.error.range &&
              currentPartial(step.surface)?.completeFrom === held.preparation.completeFrom
            ) {
              recordExperimentRefusal(
                model.db,
                "history",
                held.preparation,
                held.error,
                held.error.range
              );
              saveTurn(model.db, step.surface, startedAt, reason);
            } else if (fullTurn || refused) {
              saveTurn(
                model.db,
                step.surface,
                fullTurn ? startedAt : null,
                progressed && !refused ? null : reason,
                fullTurn && !progressed
              );
            } else return;
            stampCommit(model.db);
          })
          .immediate();
      }
      if (!completed) break;
    }
  } finally {
    stop.removeEventListener("abort", abort);
    reader.close();
  }
}
