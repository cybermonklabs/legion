import type { ShellMountContribution } from "../../contributions/mount";
import { AgentRegistryPoller } from "./agent-registry";

export const contribution = {
  id: "agent-registry",
  Mount: AgentRegistryPoller,
  order: 10,
  place: "signed-in",
} satisfies ShellMountContribution;
