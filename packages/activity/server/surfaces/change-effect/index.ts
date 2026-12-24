import type { SurfaceDependencies } from "../../surface-modules";
import { changeEffectRoutes, parseCases } from "./route";
import { readEvidence } from "./source";

export function routes({ store }: SurfaceDependencies) {
  const cases = parseCases(process.env.ACTIVITY_CHANGE_EFFECT_CASES);
  return changeEffectRoutes(cases, (input, signal, numbers) =>
    readEvidence(store, input, signal, numbers)
  );
}
