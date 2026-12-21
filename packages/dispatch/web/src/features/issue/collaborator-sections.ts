import type { LegionStepRole } from "@legion/contracts";
import { isLegionRole, isStepRole, LEGION_ROLES } from "@legion/contracts/legion-roles";

import type {
  IssueCollaboratorAgent,
  IssueCollaboratorLegionAgent,
  IssueCollaboratorPerson,
  IssueCollaborators,
} from "../../api/types";

/** The three collaborator sections, in the order the reader meets them. Each holds the server's
 *  own order: agents by role and then newest first, then other sessions and people newest first. */
interface CollaboratorSections {
  /** Legion agents by role: the six in the order of the default steps (`LEGION_ROLES`), then each role
   *  the deployment or the issue's plan defines by name, each role's newest first. */
  readonly legion: readonly {
    readonly role: LegionStepRole;
    readonly agents: readonly IssueCollaboratorLegionAgent[];
  }[];
  /** Every other agent session, the most recently active first. */
  readonly others: readonly IssueCollaboratorAgent[];
  /** People, in the server's order (newest first). */
  readonly people: readonly IssueCollaboratorPerson[];
}

export function collaboratorSections(collaborators: IssueCollaborators): CollaboratorSections {
  /** Whether this row is held by a role of an issue, which is what puts it in a Legion section:
   *  one of the six, a role the deployment defines or a role the issue's plan defines
   *  (`isStepRole`). A row with no Legion record, and one naming a role outside that grammar, both
   *  belong to `others`. */
  const known = (agent: IssueCollaboratorAgent): agent is IssueCollaboratorLegionAgent =>
    agent.legion !== null && isStepRole(agent.legion.role);
  // The document types every list as nullable, though this handler always sends `[]`.
  const agents = collaborators.agents ?? [];
  const legion = agents.filter(known);
  // Each role the deployment or the issue's plan defines that the list holds, by name, the order
  // the server lists them in after the six.
  const definedRoles = [
    ...new Set(legion.map((agent) => agent.legion.role).filter((role) => !isLegionRole(role))),
  ].sort();
  return {
    // A section is the role's slice of the server's list, in the order it sent them: the server
    // ordered the registry's agents by role and then newest first, so a filter is the whole of
    // this. The roles decide which sections there are and where each one sits, which is the same
    // order; a role nobody worked has no section.
    legion: [...LEGION_ROLES, ...definedRoles].flatMap((role) => {
      const roleAgents = legion.filter((agent) => agent.legion.role === role);
      return roleAgents.length === 0 ? [] : [{ agents: roleAgents, role }];
    }),
    // Every session no Legion section holds, so a registry entry naming a role outside the grammar
    // is listed rather than dropped from the page. The server's order again.
    others: agents.filter((agent) => !known(agent)),
    people: collaborators.people ?? [],
  };
}
