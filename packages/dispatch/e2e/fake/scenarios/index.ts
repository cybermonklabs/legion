import { agentHeldScenario } from "./agent-held";
import { agentSendScenario } from "./agent-send";
import { commandBarScenario } from "./command-bar";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

export const scenarios: Readonly<Record<string, () => Scenario>> = {
  "agent-held": agentHeldScenario,
  "agent-send": agentSendScenario,
  "command-bar": commandBarScenario,
  shell: shellScenario,
};

export const DEFAULT_SCENARIO = "shell";
