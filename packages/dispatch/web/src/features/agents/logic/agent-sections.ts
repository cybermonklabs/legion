import type { Agent } from "../../../api/types";
import { AGENT_GROUPS, type AgentGroup } from "../agent-groups";

export interface ListSection {
  readonly agents: readonly Agent[];
  readonly group: AgentGroup;
  readonly id: string;
  readonly matching: readonly Agent[];
}

export function stateSections(
  grouped: Readonly<Record<AgentGroup, readonly Agent[]>>,
  matches: (agent: Agent, group: AgentGroup) => boolean
): readonly ListSection[] {
  return AGENT_GROUPS.map((group) => ({
    agents: grouped[group],
    group,
    id: group,
    matching: grouped[group].filter((agent) => matches(agent, group)),
  }));
}
