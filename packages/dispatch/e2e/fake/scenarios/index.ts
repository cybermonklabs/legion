import { agentHeldScenario } from "./agent-held";
import { agentSendScenario } from "./agent-send";
import { foldersScenario } from "./folders";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

export const scenarios: Readonly<Record<string, () => Scenario>> = {
  "agent-held": agentHeldScenario,
  "agent-send": agentSendScenario,
  folders: foldersScenario,
  shell: shellScenario,
};

export const DEFAULT_SCENARIO = "shell";
