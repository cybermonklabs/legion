import { activityScenario } from "./activity";
import { agentHeldScenario } from "./agent-held";
import { agentSendScenario } from "./agent-send";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

export const scenarios: Readonly<Record<string, () => Scenario>> = {
  activity: () => activityScenario(),
  "activity-no-agent-data": () => activityScenario(false),
  "agent-held": agentHeldScenario,
  "agent-send": agentSendScenario,
  shell: shellScenario,
};

export const DEFAULT_SCENARIO = "shell";
