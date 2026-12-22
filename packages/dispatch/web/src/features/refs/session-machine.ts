import type { Agent } from "../../api/types";

/**
 * The machine a page names for a session: the label its launch named, where it named one, else
 * the host it runs on. A session pod's host is the pod's own name, new with every pod, so its
 * launch names the machine it stands for in `machine_label`. It lives in `features/refs`, beside
 * `buildMachinePath`, so a page names a machine without importing `features/machines`.
 */
export function sessionMachine(agent: Pick<Agent, "host" | "machine_label">): string {
  return agent.machine_label ?? agent.host;
}

/**
 * The machine a page names for a session with the pod it runs in, as `<label> (<host>)` where the
 * two differ: a label names every pod of one owner, so a line a person reads to tell one pod
 * from another (a credential request's, the conversation's footer, the Agents row's hover) keeps
 * the pod too.
 */
export function sessionMachineAndHost(agent: Pick<Agent, "host" | "machine_label">): string {
  const machine = sessionMachine(agent);
  return machine === agent.host ? machine : `${machine} (${agent.host})`;
}
