import type { SurfacePreparation } from "../../model";
import { iso } from "../../selection";
import type { ExperimentSource } from "./contract";

/**
 * A surface's data as a source of the page's numbers: when the store was read for its last kept
 * write (null when it has none), and, when that write is not of this data set's generation or
 * there is none, why: the surface's recorded failure, or else that the last refresh did not
 * prepare it.
 */
export function surfaceSource(
  preparation: SurfacePreparation | null,
  generation: string
): ExperimentSource {
  const observedAt = preparation?.observedAt ?? null;
  return {
    observedAt: observedAt === null ? null : iso(observedAt),
    reason:
      preparation?.generation === generation
        ? null
        : (preparation?.reason ?? "the last refresh did not prepare it"),
  };
}
