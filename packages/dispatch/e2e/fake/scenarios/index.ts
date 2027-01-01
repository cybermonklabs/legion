import { commandBarScenario } from "./command-bar";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

/** Every scenario `bun run ui --scenario <name>` can start. Add one here to draw a page the
 *  others do not reach. */
export const scenarios: Readonly<Record<string, () => Scenario>> = {
  "command-bar": commandBarScenario,
  shell: shellScenario,
};

export const DEFAULT_SCENARIO = "shell";
