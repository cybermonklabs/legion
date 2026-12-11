import type { components } from "@legion/contracts/dispatch-api";
import { fixtureRequest } from "./shape";

export const LENS_CHAIN_LENGTH = 60;

/** Each invocation is triggered by its predecessor; the node-list boundary lies before lens 51. */
export async function seedLensChain(key: string, on: string, kind: string) {
  const lenses: components["schemas"]["LensInvoked"][] = [];
  for (let index = 0; index < LENS_CHAIN_LENGTH; index += 1) {
    const previous = lenses.at(-1);
    lenses.push(
      await fixtureRequest<components["schemas"]["LensInvoked"]>(`/api/v1/issues/${key}/lenses`, {
        findings: [`Synthetic finding ${index + 1}.`],
        kind,
        on,
        ...(previous === undefined ? {} : { triggered_by: previous.address }),
        verdict: `Synthetic verdict ${index + 1}.`,
      })
    );
  }
  return {
    first: lenses.slice(0, 50),
    key,
    lenses,
    on,
    remaining: 10,
    stoppedAt: lenses[50]?.address,
  };
}
