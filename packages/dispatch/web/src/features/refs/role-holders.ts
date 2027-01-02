import type { AgentStateRow } from "@legion/contracts";
import type { CollaboratorV2 } from "@legion/contracts/dispatch-api-v2";
import { createContext } from "react";
import type { CollaboratorLegionAgent } from "../../api/read-shapes";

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
  readonly CollaboratorV2[],
  ReadonlyMap<string, CollaboratorLegionAgent>
>();

const NO_ROLES: ReadonlyMap<string, CollaboratorLegionAgent> = new Map();

export function isLegionAgent(row: CollaboratorV2): row is CollaboratorLegionAgent {
  return row.legion !== undefined;
}

export function recordedRoles(
  collaborators: readonly CollaboratorV2[] | undefined
): ReadonlyMap<string, CollaboratorLegionAgent> {
  if (collaborators === undefined) return NO_ROLES;
  const known = recordedOf.get(collaborators);
  if (known !== undefined) return known;
  const roles = new Map<string, CollaboratorLegionAgent>();
  for (const agent of collaborators) {
    if (!isLegionAgent(agent)) continue;
    const shown = roles.get(agent.legion.role_token);
    if (
      shown === undefined ||
      (shown.legion.replaced_by !== null && agent.legion.replaced_by === null)
    ) {
      roles.set(agent.legion.role_token, agent);
    }
  }
  recordedOf.set(collaborators, roles);
  return roles;
}

export const RecordIssue = createContext<string | undefined>(undefined);
