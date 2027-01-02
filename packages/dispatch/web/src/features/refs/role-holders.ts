import type { IssueCollaboratorAgent } from "@legion/contracts";
import type { AgentStateRow } from "@legion/contracts/dispatch-api-v2";
import { createContext } from "react";
import type { IssueCollaboratorLegionAgent } from "../../api/read-shapes";

type HoldsRoles = Pick<AgentStateRow, "roles">;

const holdersOf = new WeakMap<readonly HoldsRoles[], ReadonlyMap<string, HoldsRoles>>();

export function roleHolders<Row extends HoldsRoles>(
  agents: readonly Row[]
): ReadonlyMap<string, Row> {
  const known = holdersOf.get(agents);
  if (known !== undefined) return known as ReadonlyMap<string, Row>;
  const holders = new Map<string, Row>();
  for (const agent of agents) {
    for (const role of agent.roles ?? []) holders.set(role, agent);
  }
  holdersOf.set(agents, holders);
  return holders;
}

const recordedOf = new WeakMap<
  readonly IssueCollaboratorAgent[],
  ReadonlyMap<string, IssueCollaboratorLegionAgent>
>();

const NO_ROLES: ReadonlyMap<string, IssueCollaboratorLegionAgent> = new Map();

function isLegionAgent(agent: IssueCollaboratorAgent): agent is IssueCollaboratorLegionAgent {
  return agent.legion !== null;
}

export function recordedRoles(
  agents: readonly IssueCollaboratorAgent[] | null | undefined
): ReadonlyMap<string, IssueCollaboratorLegionAgent> {
  if (agents === null || agents === undefined) return NO_ROLES;
  const known = recordedOf.get(agents);
  if (known !== undefined) return known;
  const roles = new Map<string, IssueCollaboratorLegionAgent>();
  for (const agent of agents) {
    if (!isLegionAgent(agent)) continue;
    const shown = roles.get(agent.legion.role_token);
    if (
      shown === undefined ||
      (shown.legion.replaced_by !== null && agent.legion.replaced_by === null)
    ) {
      roles.set(agent.legion.role_token, agent);
    }
  }
  recordedOf.set(agents, roles);
  return roles;
}

export const RecordIssue = createContext<string | undefined>(undefined);
