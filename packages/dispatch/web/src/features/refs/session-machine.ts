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
