import type { ShellMountContribution } from "../../contributions/mount";
import { AgentRegistryPoller } from "./agent-registry";

export const contribution = {
  id: "agent-registry",
  order: 10,
  place: "signed-in",
  Mount: AgentRegistryPoller,
} satisfies ShellMountContribution;
