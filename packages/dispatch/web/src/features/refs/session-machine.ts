import type { Agent } from "@legion/contracts";

export function sessionMachine(agent: Pick<Agent, "host" | "machine_label">): string {
  return agent.machine_label ?? agent.host;
}

export function sessionMachineAndHost(agent: Pick<Agent, "host" | "machine_label">): string {
  const machine = sessionMachine(agent);
  return machine === agent.host ? machine : `${machine} (${agent.host})`;
}
