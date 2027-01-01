import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

export const scenarios: Readonly<Record<string, () => Scenario>> = {
  shell: shellScenario,
};

export const DEFAULT_SCENARIO = "shell";
