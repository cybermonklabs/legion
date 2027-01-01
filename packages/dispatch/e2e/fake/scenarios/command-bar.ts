import { goingEndpoints } from "../endpoints/going";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

export function commandBarScenario(): Scenario {
  const shell = shellScenario();
  return {
    ...shell,
    description: "the command bar: a cited answer with a table, a plan of two rows, and History",
    endpoints: [
      ...shell.endpoints,
      ...goingEndpoints([{ minutesAgo: 120, words: "Which search notice did we settle on?" }]),
    ],
  };
}
