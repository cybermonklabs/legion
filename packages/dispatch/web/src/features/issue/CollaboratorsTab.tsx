import type { LegionStepRole } from "@legion/contracts";
import { isLegionRole, isStepRole, LEGION_ROLES } from "@legion/contracts/legion-roles";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { issueCollaboratorsQuery } from "../../api/queries";
import type {
  CollaboratorV2,
  IssueCollaboratorLegionAgent,
  IssueCollaboratorsV2,
} from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  card,
  textMutedOnSurface,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { AgentName } from "../refs/AgentName";
import { Timestamp } from "../refs/Timestamp";

/** A session row of the collaborators list: one that names its session. */
type SessionCollaborator = CollaboratorV2 & {
  readonly kind: "session";
  readonly session_id: string;
};

/** A person row of the collaborators list: one that names its login. */
type PersonCollaborator = CollaboratorV2 & { readonly kind: "user"; readonly login: string };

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
  readonly others: readonly SessionCollaborator[];
  /** People, in the server's order (newest first). */
  readonly people: readonly PersonCollaborator[];
}

/** The session rows of the list: `GET /api/v2/issues/{key}/collaborators` answers people and
 *  sessions as one list, each row's `kind` saying which. */
function sessionRows(collaborators: IssueCollaboratorsV2): SessionCollaborator[] {
  return (collaborators.items ?? []).filter(
    (row): row is SessionCollaborator => row.kind === "session" && row.session_id !== undefined
  );
}

export function collaboratorSections(collaborators: IssueCollaboratorsV2): CollaboratorSections {
  /** Whether this row is held by a role of an issue, which is what puts it in a Legion section:
   *  one of the six or a role the deployment defines (`isStepRole`). A row with no Legion record,
   *  and one naming a role outside that grammar, both belong to `others`. */
  const known = (agent: SessionCollaborator): agent is IssueCollaboratorLegionAgent =>
    agent.legion !== undefined && isStepRole(agent.legion.role);
  const agents = sessionRows(collaborators);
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
    people: (collaborators.items ?? []).filter(
      (row): row is PersonCollaborator => row.kind === "user" && row.login !== undefined
    ),
  };
}

function SectionHeading({ children }: { children: ReactNode }): ReactNode {
  return <h2 className={`text-sm font-semibold ${textSecondaryOnCanvas}`}>{children}</h2>;
}

/** The classes of a collaborator's row on the surface it is drawn on: the box's line and fill,
 *  the name's ink, and the detail line's. */
interface CollaboratorRowClasses {
  readonly box: string;
  readonly detail: string;
  readonly name: string;
}

/** The row a surface draws each collaborator in, in that surface's `classes`: who, then the line
 *  that says how they worked the issue. `data-collaborator` marks the row's own name, which a
 *  test selects instead of the row's shape, since the detail line can name another session (the
 *  one that replaced this row's). */
export function collaboratorRow(classes: CollaboratorRowClasses) {
  return function Row({ detail, name }: { detail: ReactNode; name: ReactNode }): ReactNode {
    return (
      <li className={`min-w-0 rounded-lg border p-3 break-words ${classes.box}`}>
        <div className={`min-w-0 font-medium ${classes.name}`} data-collaborator="">
          {name}
        </div>
        <div
          className={`mt-1 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm ${classes.detail}`}
        >
          {detail}
        </div>
      </li>
    );
  };
}

/** The tab's row: `card` carries the colours and no border width, as every other card in this
 *  app pairs it with one. */
const Row = collaboratorRow({
  box: `${borderDefault} ${card}`,
  detail: textMutedOnSurface,
  name: textPrimaryOnSurface,
});

/** What a row's detail line says of a collaborator: how they worked the issue - `assignee`,
 *  `claimed`, `posted`, `answered` - and when they last did. */
export interface WorkedProps {
  readonly lastAt: string | null;
  readonly reasons: CollaboratorV2["reasons"];
}

/** How a collaborator worked the issue, in the contract's tokens, and when they last did. */
function Worked({ lastAt, reasons }: WorkedProps): ReactNode {
  // The document types every list as nullable, though this handler always sends `[]`.
  const worked = reasons ?? [];
  return (
    <>
      {worked.length === 0 ? null : <span>{worked.join(", ")}</span>}
      {lastAt === null ? null : <Timestamp at={lastAt} />}
    </>
  );
}

/** What either list of collaborators draws from the read's answer: its three sections, each
 *  session's stored title by its id (a replaced agent's `replaced_by` is drawn by it), whether
 *  Legion's record of the issue's agents could not be read, and whether no one has worked the
 *  issue. */
export function collaboratorList(collaborators: IssueCollaboratorsV2) {
  const sections = collaboratorSections(collaborators);
  const agents = sessionRows(collaborators);
  return {
    empty: agents.length === 0 && sections.people.length === 0,
    sections,
    titles: new Map(agents.map((agent) => [agent.session_id, agent.title ?? undefined])),
    unavailable: collaborators.legion_registry === "unavailable",
  };
}

/**
 * Everyone who worked the issue, running or not (`GET /api/v2/issues/{key}/collaborators`):
 * Legion's agents by role, other agent sessions, and people. Each agent is an `AgentName` link to
 * its live conversation, its running state from the agents registry, so a replaced or stopped
 * agent is one click from the conversation it had; a person is their login as plain text, as
 * everywhere.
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
  const { empty, sections, titles, unavailable } = collaboratorList(query.data);
  return (
    <div className="min-w-0 space-y-6">
      {unavailable ? (
        <p className={`text-sm ${textMutedOnCanvas}`} role="status">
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
          <SectionHeading>Other agents</SectionHeading>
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
          <SectionHeading>People</SectionHeading>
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
