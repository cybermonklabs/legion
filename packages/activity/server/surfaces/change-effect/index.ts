import type { SurfaceDependencies } from "../../surface-modules";
import { changeEffectRoutes, parseCases } from "./route";
import { readEvidence, readMerge } from "./source";

export function routes({ store }: SurfaceDependencies) {
  const cases = parseCases(process.env.ACTIVITY_CHANGE_EFFECT_CASES);
  return changeEffectRoutes(cases, {
    evidence: (input, signal, numbers) => readEvidence(store, input, signal, numbers),
    merge: (repository, number, cutoffMs, signal) =>
      readMerge(store, repository, number, cutoffMs, signal),
  });
}
