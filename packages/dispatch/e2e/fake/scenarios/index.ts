import { absenceUnknownScenario } from "./absence-unknown";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

/** Every scenario `bun run ui --scenario <name>` can start. Add one here to draw a page the
 *  others do not reach. */
export const scenarios: Readonly<Record<string, () => Scenario>> = {
  "absence-unknown": absenceUnknownScenario,
  shell: shellScenario,
};

export const DEFAULT_SCENARIO = "shell";
