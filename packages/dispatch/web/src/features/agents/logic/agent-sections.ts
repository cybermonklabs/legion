import type { Agent } from "../../../api/types";
import { type MachineSummary, machineList } from "../../machines/machine-model";
import { sessionMachine } from "../../refs/session-machine";
import { AGENT_GROUPS, type AgentGroup } from "../agent-groups";

type SectionHeading =
  | { readonly group: AgentGroup; readonly kind: "state" }
  | { readonly kind: "machine"; readonly machine: MachineSummary; readonly needsYou: number };

export interface ListSection {
  readonly agents: readonly Agent[];
  readonly heading: SectionHeading;
  readonly id: string;
  readonly matching: readonly Agent[];
}

type GroupedAgents = Readonly<Record<AgentGroup, readonly Agent[]>>;
type Matches = (agent: Agent, group: AgentGroup) => boolean;

export function stateSections(grouped: GroupedAgents, matches: Matches): readonly ListSection[] {
  return AGENT_GROUPS.map((group) => ({
    agents: grouped[group],
    heading: { group, kind: "state" },
    id: group,
    matching: grouped[group].filter((agent) => matches(agent, group)),
  }));
}

export function machineSections(grouped: GroupedAgents, matches: Matches): readonly ListSection[] {
  const inStateOrder = AGENT_GROUPS.flatMap((group) =>
    grouped[group].map((agent) => ({ agent, group }))
  );
  return machineList(inStateOrder.map(({ agent }) => agent)).map((machine) => {
    const onMachine = inStateOrder.filter(({ agent }) => sessionMachine(agent) === machine.machine);
    return {
      agents: onMachine.map(({ agent }) => agent),
      heading: {
        kind: "machine",
        machine,
        needsYou: onMachine.filter(({ group }) => group === "needs-you").length,
      },
      id: `machine:${machine.machine}`,
      matching: onMachine
        .filter(({ agent, group }) => matches(agent, group))
        .map(({ agent }) => agent),
    };
  });
}
