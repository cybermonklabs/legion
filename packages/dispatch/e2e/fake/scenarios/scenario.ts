import type { AgentStreamFrame } from "@legion/contracts/agent-stream";

import type { Endpoint } from "../endpoint";
import type { World } from "../world";

export interface Scenario {
  readonly description: string;
  readonly endpoints: readonly Endpoint[];
  readonly world: World;
  readonly start: string;
  readonly agentFrames?: readonly AgentStreamFrame[];
}
