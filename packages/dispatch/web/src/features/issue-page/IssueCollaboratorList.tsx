import type { IssueCollaboratorPerson, LegionRole } from "@legion/contracts";
import { isLegionRole } from "@legion/contracts/legion-roles";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode, RefObject } from "react";

import { issueCollaboratorsQuery } from "../../api/queries";
import { Timestamp } from "../../components/list/age";
import { ListMoreControl } from "../../components/ShowMore";
import { useRetryHandOff } from "../../hooks/useFocusHandOff";
import { pagePaperBg } from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { useFailedReadLine } from "../conversation/failed-read-line";
import { AgentName } from "../refs/AgentName";
import { standsFailed } from "../refs/reference-target";
import { collaboratorSections } from "./collaborator-sections";
import { DetailsErrorLine, retryRead } from "./details-error";
import { groupsDrawn, useListPages } from "./details-leaves";
import { pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, EMPTY_STATE_LINES, STATE_LINES } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";

const ROLE_WORDS: Readonly<Record<LegionRole, string>> = CONTROL_LABELS.collaborator_roles;
const REASON_WORDS: Readonly<
  Record<NonNullable<IssueCollaboratorPerson["reasons"]>[number], string>
> = CONTROL_LABELS.collaborator_reasons;

function SectionHeading({ children }: { children: ReactNode }): ReactNode {
  return (
    <h2 className={`text-sm font-semibold ${pageMutedText}`} {...pageChrome}>
      {children}
    </h2>
  );
}

function Row({ children }: { children: ReactNode }): ReactNode {
  return (
    <li className={`min-w-0 rounded-lg border p-3 break-words ${pageLineBorder} ${pagePaperBg}`}>
      {children}
    </li>
  );
}

function RowName({ children }: { children: ReactNode }): ReactNode {
  return (
    <div className={`min-w-0 font-medium ${pageInkText}`} data-collaborator="">
      {children}
    </div>
  );
}

function RowDetail({ children }: { children: ReactNode }): ReactNode {
  return (
    <div
      className={`mt-1 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm ${pageMutedText}`}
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
      {worked.length === 0 ? null : (
        <span {...pageChrome}>{worked.map((reason) => REASON_WORDS[reason]).join(", ")}</span>
      )}
      {lastAt === null ? null : <Timestamp at={lastAt} />}
    </RowDetail>
  );
}

export function IssueCollaboratorList({
  issueKey,
  owner,
}: {
  issueKey: string;
  owner: RefObject<HTMLElement | null>;
}): ReactNode {
  const read = issueCollaboratorsQuery(issueKey);
  const query = useQuery(read);
  const legionPages = useListPages();
  const otherPages = useListPages<HTMLUListElement>();
  const peoplePages = useListPages<HTMLUListElement>();
  const retry = useRetryHandOff(() => owner.current);
  const refreshFailed = useFailedReadLine("collaborators", read.queryKey, query);
  const failure = standsFailed(query) ? (
    <DetailsErrorLine
      error={query.error}
      failure={query.errorUpdateCount}
      message={ANSWER_LINES.collaborators_unreadable}
      onRetry={retryRead(query)}
      {...retry}
      retrying={query.isFetching}
    />
  ) : null;
  if (query.data === undefined) {
    return (
      failure ?? (
        <p className={`text-sm ${pageQuietText}`} {...pageChrome}>
          {ANSWER_LINES.loading_collaborators}
        </p>
      )
    );
  }
  const collaborators = query.data;
  const sections = collaboratorSections(collaborators);
  const titles = new Map(
    (collaborators.agents ?? []).map((agent) => [agent.session_id, agent.title ?? undefined])
  );
  const unavailable = collaborators.legion_registry === "unavailable";
  const empty =
    (collaborators.agents ?? []).length === 0 && (collaborators.people ?? []).length === 0;
  return (
    <section aria-label={PROPERTY_LABELS.collaborators} className="min-w-0 space-y-6">
      {refreshFailed}
      {unavailable ? (
        <p className={`text-sm ${pageMutedText}`} role="status" {...pageChrome}>
          {STATE_LINES.legion_record_unreadable}
        </p>
      ) : null}
      {empty && !unavailable ? (
        <p className={`text-sm ${pageQuietText}`} {...pageChrome}>
          {EMPTY_STATE_LINES.no_collaborators}
        </p>
      ) : null}
      {sections.legion.length === 0 ? null : (
        <section
          aria-label={CONTROL_LABELS.collaborators_legion}
          className="space-y-3"
          ref={legionPages.list}
        >
          <SectionHeading>{CONTROL_LABELS.collaborators_legion}</SectionHeading>
          {groupsDrawn(sections.legion, ({ agents }) => agents, legionPages.drawn).map(
            ({ entries, group: { role } }) => {
              const word = isLegionRole(role) ? ROLE_WORDS[role] : role;
              return (
                <section aria-label={word} className="space-y-2" key={role}>
                  <h3 className={`text-xs font-semibold ${pageQuietText}`} {...pageChrome}>
                    {word}
                  </h3>
                  <ul className="space-y-2">
                    {entries.map((agent) => (
                      <Row key={agent.session_id}>
                        <RowName>
                          <AgentName
                            sessionId={agent.session_id}
                            storedTitle={agent.title ?? undefined}
                          />
                        </RowName>
                        <RowDetail>
                          <span>
                            <span {...pageChrome}>{CONTROL_LABELS.collaborator_started}</span>{" "}
                            <Timestamp at={agent.legion.started_at} />
                          </span>
                          {agent.legion.replaced_by === null ? null : (
                            <span data-replaced-by={agent.legion.replaced_by}>
                              <span {...pageChrome}>{CONTROL_LABELS.collaborator_replaced_by}</span>{" "}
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
              );
            }
          )}
          <ListMoreControl
            more={legionPages.more(
              sections.legion.reduce((count, { agents }) => count + agents.length, 0),
              { entry: (index) => legionPages.list.current?.querySelectorAll("li")[index] }
            )}
          />
        </section>
      )}
      {sections.others.length === 0 ? null : (
        <section aria-label={CONTROL_LABELS.collaborators_others} className="space-y-2">
          <SectionHeading>{CONTROL_LABELS.collaborators_others}</SectionHeading>
          <ul className="space-y-2" ref={otherPages.list}>
            {sections.others.slice(0, otherPages.drawn).map((agent) => (
              <Row key={agent.session_id}>
                <RowName>
                  <AgentName sessionId={agent.session_id} storedTitle={agent.title ?? undefined} />
                </RowName>
                <Worked lastAt={agent.last_at} reasons={agent.reasons} />
              </Row>
            ))}
          </ul>
          <ListMoreControl more={otherPages.more(sections.others.length)} />
        </section>
      )}
      {sections.people.length === 0 ? null : (
        <section aria-label={CONTROL_LABELS.collaborators_people} className="space-y-2">
          <SectionHeading>{CONTROL_LABELS.collaborators_people}</SectionHeading>
          <ul className="space-y-2" ref={peoplePages.list}>
            {sections.people.slice(0, peoplePages.drawn).map((person) => (
              <Row key={person.login}>
                <RowName>{person.login}</RowName>
                <Worked lastAt={person.last_at} reasons={person.reasons} />
              </Row>
            ))}
          </ul>
          <ListMoreControl more={peoplePages.more(sections.people.length)} />
        </section>
      )}
    </section>
  );
}
