import { agentHeldScenario } from "./agent-held";
import { agentSendScenario } from "./agent-send";
import { foldersScenario } from "./folders";
import { longListsScenario } from "./long-lists";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

export const scenarios: Readonly<Record<string, () => Scenario>> = {
  "agent-held": agentHeldScenario,
  "agent-send": agentSendScenario,
  folders: foldersScenario,
  "long-lists": longListsScenario,
  shell: shellScenario,
};

export const DEFAULT_SCENARIO = "shell";
