import type { SurfaceDependencies } from "../../surface-modules";
import { createAncestry } from "./ancestry";
import { changeEffectRoutes, parseCases } from "./route";
import { readEvidence, readMerge } from "./source";

export function routes({ store, dispatchOrigin }: SurfaceDependencies) {
  const cases = parseCases(process.env.ACTIVITY_CHANGE_EFFECT_CASES);
  const tokenFile = process.env.ACTIVITY_GITHUB_TOKEN_FILE;
  // The file is read at each call so that a rotated token takes effect without a restart.
  const ancestry = createAncestry({
    token: async () => (tokenFile ? (await Bun.file(tokenFile).text()).trim() || null : null),
  });
  return changeEffectRoutes(cases, {
    evidence: (input, signal, changeNumbers) =>
      readEvidence(store, input, signal, {
        ancestry,
        dispatchOrigin: dispatchOrigin ?? null,
        changeNumbers,
      }),
    merge: (repository, number, cutoffMs, signal) =>
      readMerge(store, repository, number, cutoffMs, signal),
  });
}
