import { agentHeldScenario } from "./agent-held";
import { agentSendScenario } from "./agent-send";
import { conversationScenario } from "./conversation";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

/** Every scenario `bun run ui --scenario <name>` can start. Add one here to draw a page the
 *  others do not reach. */
export const scenarios: Readonly<Record<string, () => Scenario>> = {
  "agent-held": agentHeldScenario,
  "agent-send": agentSendScenario,
  shell: shellScenario,
  conversation: conversationScenario,
};

export const DEFAULT_SCENARIO = "shell";
