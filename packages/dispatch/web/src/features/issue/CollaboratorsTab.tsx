import type { LegionStepRole } from "@legion/contracts";
import { isLegionRole, isStepRole, LEGION_ROLES } from "@legion/contracts/legion-roles";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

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
    agent.legion !== null && isStepRole(agent.legion.role);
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

function Row({ detail, name }: { detail: ReactNode; name: ReactNode }): ReactNode {
  return (
    <li className={`min-w-0 rounded-lg border p-3 break-words ${borderDefault} ${card}`}>
      <div className={`min-w-0 font-medium ${textPrimaryOnSurface}`} data-collaborator="">
        {name}
      </div>
      <div
        className={`mt-1 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm ${textMutedOnSurface}`}
      >
        {detail}
      </div>
    </li>
  );
}

/** How a collaborator worked the issue - `assignee`, `claimed`, `posted`, `answered` - and when
 *  they last did. */
function Worked({
  lastAt,
  reasons,
}: {
  lastAt: string | null;
  reasons: IssueCollaboratorPerson["reasons"];
}): ReactNode {
  // The document types every list as nullable, though this handler always sends `[]`.
  const worked = reasons ?? [];
  return (
    <>
      {worked.length === 0 ? null : <span>{worked.join(", ")}</span>}
      {lastAt === null ? null : <Timestamp at={lastAt} />}
    </>
  );
}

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
              <h3 className={`text-xs font-semibold uppercase ${textMutedOnCanvas}`}>{role}</h3>
              <ul className="space-y-2">
                {agents.map((agent) => (
                  <Row
                    detail={
                      <>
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
                      </>
                    }
                    key={agent.session_id}
                    name={
                      <AgentName
                        sessionId={agent.session_id}
                        storedTitle={agent.title ?? undefined}
                      />
                    }
                  />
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
              <Row
                detail={<Worked lastAt={agent.last_at} reasons={agent.reasons} />}
                key={agent.session_id}
                name={
                  <AgentName sessionId={agent.session_id} storedTitle={agent.title ?? undefined} />
                }
              />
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
              <Row
                detail={<Worked lastAt={person.last_at} reasons={person.reasons} />}
                key={person.login}
                name={person.login}
              />
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}
