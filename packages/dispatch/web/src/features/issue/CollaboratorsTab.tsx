import type { LegionStepRole } from "@legion/contracts";
import { isLegionRole, isStepRole, LEGION_ROLES } from "@legion/contracts/legion-roles";
import { EmptyState } from "@legion/design/components/EmptyState";
import {
  Row as FoundationRow,
  RowGrid,
  RowMetadata,
  RowState,
} from "@legion/design/components/Row";
import { textMutedOnCanvas, textPrimaryOnSurface } from "@legion/design/theme/classes";
import {
  borderDefault,
  card,
  textMutedOnSurface,
  textSecondaryOnCanvas,
} from "@legion/design/theme/shell-classes";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { issueCollaboratorsQuery } from "../../api/queries";
import type {
  IssueCollaboratorAgent,
  IssueCollaboratorLegionAgent,
  IssueCollaboratorPerson,
  IssueCollaborators,
} from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { AgentName } from "../refs/AgentName";
import { Timestamp } from "../refs/Timestamp";

/** The tab's three sections, in the order the reader meets them. Each holds the server's own
 *  order, which the contract states: the registry's agents first, by role (the six in workflow
 *  order, then every role the deployment defines, by name) and then newest first, then the rest
 *  newest first, and people newest first. */
export interface CollaboratorSections {
  /** Legion agents by role: the six in the order of the default steps (`LEGION_ROLES`), then each role the
   *  deployment defines by name, each role's newest first. */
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
   *  one of the six or a role the deployment defines (`isStepRole`). A row with no Legion record,
   *  and one naming a role outside that grammar, both belong to `others`. */
  const known = (agent: IssueCollaboratorAgent): agent is IssueCollaboratorLegionAgent =>
    agent.legion !== null && isStepRole(agent.legion.role);
  // The document types every list as nullable, though this handler always sends `[]`.
  const agents = collaborators.agents ?? [];
  const legion = agents.filter(known);
  // Each role the deployment defines that the list holds, by name, the order the server lists
  // them in after the six.
  const deploymentRoles = [
    ...new Set(legion.map((agent) => agent.legion.role).filter((role) => !isLegionRole(role))),
  ].sort();
  return {
    // A section is the role's slice of the server's list, in the order it sent them: the server
    // ordered the registry's agents by role and then newest first, so a filter is the whole of
    // this. The roles decide which sections there are and where each one sits, which is the same
    // order; a role nobody worked has no section.
    legion: [...LEGION_ROLES, ...deploymentRoles].flatMap((role) => {
      const roleAgents = legion.filter((agent) => agent.legion.role === role);
      return roleAgents.length === 0 ? [] : [{ agents: roleAgents, role }];
    }),
    // Every session no Legion section holds, so a registry entry naming a role outside the grammar
    // is listed rather than dropped from the page. The server's order again.
    others: agents.filter((agent) => !known(agent)),
    people: collaborators.people ?? [],
  };
}

function SectionHeading({ children }: { children: ReactNode }): ReactNode {
  return <h2 className={`type-body font-semibold ${textSecondaryOnCanvas}`}>{children}</h2>;
}

type CollaboratorRowValue =
  | {
      readonly kind: "legion";
      readonly agent: IssueCollaboratorLegionAgent;
      readonly replacementTitle: string | undefined;
    }
  | { readonly kind: "agent"; readonly agent: IssueCollaboratorAgent }
  | { readonly kind: "person"; readonly person: IssueCollaboratorPerson };

/** Who worked the issue and when, in the row's `who` and `time` places, then how they worked it
 *  - or the session that replaced a Legion agent - in its status place. The row's name keeps its
 *  own test mark because the status can name another session: the one that replaced it. */
function Row({ value }: { value: CollaboratorRowValue }): ReactNode {
  // The document types every list as nullable, though this handler always sends `[]`.
  const worked: NonNullable<IssueCollaboratorPerson["reasons"]> =
    value.kind === "legion"
      ? []
      : ((value.kind === "agent" ? value.agent.reasons : value.person.reasons) ?? []);
  const lastAt =
    value.kind === "legion"
      ? null
      : value.kind === "agent"
        ? value.agent.last_at
        : value.person.last_at;
  const replacedBy = value.kind === "legion" ? value.agent.legion.replaced_by : null;
  return (
    <li className={`min-w-0 rounded-card border p-3 break-words ${borderDefault} ${card}`}>
      <FoundationRow>
        <RowGrid>
          <RowMetadata className={`type-body ${textMutedOnSurface}`}>
            <div className={`min-w-0 font-medium ${textPrimaryOnSurface}`} data-collaborator="">
              {value.kind === "person" ? (
                value.person.login
              ) : (
                <AgentName
                  sessionId={value.agent.session_id}
                  storedTitle={value.agent.title ?? undefined}
                />
              )}
            </div>
            {value.kind === "legion" ? (
              <span>
                started <Timestamp at={value.agent.legion.started_at} ownStop />
              </span>
            ) : lastAt === null ? null : (
              <Timestamp at={lastAt} ownStop />
            )}
          </RowMetadata>
          {replacedBy === null && worked.length === 0 ? null : (
            <RowState className={`type-body ${textMutedOnSurface}`}>
              {value.kind === "legion" && replacedBy !== null ? (
                <span data-replaced-by={replacedBy}>
                  replaced by{" "}
                  <AgentName inline sessionId={replacedBy} storedTitle={value.replacementTitle} />
                </span>
              ) : null}
              {worked.length === 0 ? null : <span>{worked.join(", ")}</span>}
            </RowState>
          )}
        </RowGrid>
      </FoundationRow>
    </li>
  );
}

/**
 * Everyone who worked the issue, running or not (`GET /issues/{key}/collaborators`): Legion's
 * agents by role, other agent sessions, and people. Each agent is an `AgentName` link to its live
 * conversation, its running state from the agents registry, so a replaced or stopped agent is one
 * click from the conversation it had; a person is their login as plain text, as everywhere.
 */
export function CollaboratorsTab({ issueKey }: { issueKey: string }): ReactNode {
  const query = useQuery(issueCollaboratorsQuery(issueKey));
  if (query.isPending) {
    return <p className={textMutedOnCanvas}>Loading collaborators…</p>;
  }
  if (query.isError) {
    return (
      <QueryError
        message="Couldn't load who worked this issue."
        onRetry={() => void query.refetch()}
        retrying={query.isFetching}
      />
    );
  }
  const collaborators = query.data;
  const sections = collaboratorSections(collaborators);
  const agents = collaborators.agents ?? [];
  const titles = new Map(agents.map((agent) => [agent.session_id, agent.title ?? undefined]));
  const unavailable = collaborators.legion_registry === "unavailable";
  const empty = agents.length === 0 && sections.people.length === 0;
  return (
    <div className="min-w-0 space-y-6">
      {unavailable ? (
        <p className={`type-body ${textMutedOnCanvas}`} role="status">
          Legion&apos;s record of this issue&apos;s agents could not be read.
        </p>
      ) : null}
      {empty && !unavailable ? (
        <EmptyState label="Collaborators empty state" message="No one has worked this issue yet." />
      ) : null}
      {sections.legion.length === 0 ? null : (
        <section aria-label="Legion agents" className="space-y-3">
          <SectionHeading>Legion agents</SectionHeading>
          {sections.legion.map(({ agents, role }) => (
            <section aria-label={role} className="space-y-2" key={role}>
              <h3 className={`type-meta font-semibold uppercase ${textMutedOnCanvas}`}>{role}</h3>
              <ul className="space-y-2">
                {agents.map((agent) => (
                  <Row
                    key={agent.session_id}
                    value={{
                      kind: "legion",
                      agent,
                      replacementTitle:
                        agent.legion.replaced_by === null
                          ? undefined
                          : titles.get(agent.legion.replaced_by),
                    }}
                  />
                ))}
              </ul>
            </section>
          ))}
        </section>
      )}
      {sections.others.length === 0 ? null : (
        <section aria-label="Other agents" className="space-y-2">
          <SectionHeading>Other agents</SectionHeading>
          <ul className="space-y-2">
            {sections.others.map((agent) => (
              <Row key={agent.session_id} value={{ kind: "agent", agent }} />
            ))}
          </ul>
        </section>
      )}
      {sections.people.length === 0 ? null : (
        <section aria-label="People" className="space-y-2">
          <SectionHeading>People</SectionHeading>
          <ul className="space-y-2">
            {sections.people.map((person) => (
              <Row key={person.login} value={{ kind: "person", person }} />
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}
