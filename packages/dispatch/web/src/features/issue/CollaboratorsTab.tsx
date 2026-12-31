import type { LegionStepRole } from "@legion/contracts";
import { isLegionRole, isStepRole, LEGION_ROLES } from "@legion/contracts/legion-roles";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { isReadRefusal } from "../../api/client";
import { issueCollaboratorsQuery } from "../../api/queries";
import type {
  IssueCollaboratorAgent,
  IssueCollaboratorLegionAgent,
  IssueCollaboratorPerson,
  IssueCollaborators,
} from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { Timestamp } from "../../components/list/age";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  card,
  textMutedOnSurface,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { AgentName } from "../refs/AgentName";

export interface CollaboratorSections {
  readonly legion: readonly {
    readonly role: LegionStepRole;
    readonly agents: readonly IssueCollaboratorLegionAgent[];
  }[];
  readonly others: readonly IssueCollaboratorAgent[];
  readonly people: readonly IssueCollaboratorPerson[];
}

export function collaboratorSections(collaborators: IssueCollaborators): CollaboratorSections {
  const known = (agent: IssueCollaboratorAgent): agent is IssueCollaboratorLegionAgent =>
    agent.legion !== undefined && isStepRole(agent.legion.role);
  const agents = collaborators.agents ?? [];
  const legion = agents.filter(known);
  const definedRoles = [
    ...new Set(legion.map((agent) => agent.legion.role).filter((role) => !isLegionRole(role))),
  ].sort();
  return {
    legion: [...LEGION_ROLES, ...definedRoles].flatMap((role) => {
      const roleAgents = legion.filter((agent) => agent.legion.role === role);
      return roleAgents.length === 0 ? [] : [{ agents: roleAgents, role }];
    }),
    others: agents.filter((agent) => !known(agent)),
    people: collaborators.people ?? [],
  };
}

function SectionHeading({ children, first }: { children: ReactNode; first: boolean }): ReactNode {
  return (
    <h2
      className={`text-sm font-semibold ${textSecondaryOnCanvas}`}
      {...{ elementtiming: first ? "issue-panel-content" : undefined }}
    >
      {children}
    </h2>
  );
}

function Row({ children }: { children: ReactNode }): ReactNode {
  return (
    <li className={`min-w-0 rounded-lg border p-3 break-words ${borderDefault} ${card}`}>
      {children}
    </li>
  );
}

function RowName({ children }: { children: ReactNode }): ReactNode {
  return (
    <div className={`min-w-0 font-medium ${textPrimaryOnSurface}`} data-collaborator="">
      {children}
    </div>
  );
}

function RowDetail({ children }: { children: ReactNode }): ReactNode {
  return (
    <div
      className={`mt-1 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm ${textMutedOnSurface}`}
    >
      {children}
    </div>
  );
}

function Worked({
  lastAt,
  reasons,
}: {
  lastAt: string | null;
  reasons: IssueCollaboratorPerson["reasons"];
}): ReactNode {
  const worked = reasons ?? [];
  return (
    <RowDetail>
      {worked.length === 0 ? null : <span>{worked.join(", ")}</span>}
      {lastAt === null ? null : <Timestamp at={lastAt} />}
    </RowDetail>
  );
}

export function CollaboratorsTab({ issueKey }: { issueKey: string }): ReactNode {
  const query = useQuery(issueCollaboratorsQuery(issueKey));
  if (query.isPending) {
    return <p className={textMutedOnCanvas}>Loading collaborators…</p>;
  }
  if (query.data === undefined || isReadRefusal(query.error)) {
    return (
      <QueryError
        message="Couldn't load who worked this issue."
        onRetry={() => query.refetch()}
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
      {query.isError ? (
        <QueryError
          message="Could not refresh who worked this issue. Showing what was last loaded."
          onRetry={() => query.refetch()}
          retrying={query.isFetching}
        />
      ) : null}
      {unavailable ? (
        <p
          className={`text-sm ${textMutedOnCanvas}`}
          role="status"
          {...{ elementtiming: "issue-panel-content" }}
        >
          Legion&apos;s record of this issue&apos;s agents could not be read.
        </p>
      ) : null}
      {empty && !unavailable ? (
        <EmptyState
          elementTiming="issue-panel-empty"
          label="Collaborators empty state"
          message="No one has worked this issue yet."
        />
      ) : null}
      {sections.legion.length === 0 ? null : (
        <section aria-label="Legion agents" className="space-y-3">
          <SectionHeading first>Legion agents</SectionHeading>
          {sections.legion.map(({ agents, role }) => (
            <section aria-label={role} className="space-y-2" key={role}>
              <h3 className={`text-xs font-semibold ${textMutedOnCanvas}`}>{role}</h3>
              <ul className="space-y-2">
                {agents.map((agent) => (
                  <Row key={agent.session_id}>
                    <RowName>
                      <AgentName
                        sessionId={agent.session_id}
                        storedTitle={agent.title ?? undefined}
                      />
                    </RowName>
                    <RowDetail>
                      <span>
                        started <Timestamp at={agent.legion.started_at} />
                      </span>
                      {agent.legion.replaced_by === null ? null : (
                        <span data-replaced-by={agent.legion.replaced_by}>
                          replaced by{" "}
                          <AgentName
                            inline
                            sessionId={agent.legion.replaced_by}
                            storedTitle={titles.get(agent.legion.replaced_by)}
                          />
                        </span>
                      )}
                    </RowDetail>
                  </Row>
                ))}
              </ul>
            </section>
          ))}
        </section>
      )}
      {sections.others.length === 0 ? null : (
        <section aria-label="Other agents" className="space-y-2">
          <SectionHeading first={sections.legion.length === 0}>Other agents</SectionHeading>
          <ul className="space-y-2">
            {sections.others.map((agent) => (
              <Row key={agent.session_id}>
                <RowName>
                  <AgentName sessionId={agent.session_id} storedTitle={agent.title ?? undefined} />
                </RowName>
                <Worked lastAt={agent.last_at} reasons={agent.reasons} />
              </Row>
            ))}
          </ul>
        </section>
      )}
      {sections.people.length === 0 ? null : (
        <section aria-label="People" className="space-y-2">
          <SectionHeading first={sections.legion.length === 0 && sections.others.length === 0}>
            People
          </SectionHeading>
          <ul className="space-y-2">
            {sections.people.map((person) => (
              <Row key={person.login}>
                <RowName>{person.login}</RowName>
                <Worked lastAt={person.last_at} reasons={person.reasons} />
              </Row>
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}
