import type { LegionRole } from "@legion/contracts";
import { isLegionRole } from "@legion/contracts/legion-roles";
import { ItemRow, RowGrid, RowMetadata, RowState } from "@legion/design/components/Row";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useId } from "react";

import { issueCollaboratorsQuery } from "../../api/queries";
import type {
  IssueCollaboratorAgent,
  IssueCollaboratorLegionAgent,
  IssueCollaboratorPerson,
} from "../../api/types";
import { collaboratorSections } from "../issue/CollaboratorsTab";
import { AgentName } from "../refs/AgentName";
import { standsFailed } from "../refs/reference-target";
import { Timestamp, TimestampFact } from "../refs/Timestamp";
import { DetailsErrorLine, retryRead, useRetryHandOff } from "./details-error";
import { groupsDrawn, useListPages } from "./details-leaves";
import { PROPERTY_LABELS, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, EMPTY_STATE_LINES, STATE_LINES } from "./page-words";

/** The page's word for each Legion role's list, and for each way a collaborator worked the
 *  issue: every token the contract declares has one. */
const ROLE_WORDS: Readonly<Record<LegionRole, string>> = CONTROL_LABELS.collaborator_roles;
const REASON_WORDS: Readonly<
  Record<NonNullable<IssueCollaboratorPerson["reasons"]>[number], string>
> = CONTROL_LABELS.collaborator_reasons;

function SectionHeading({ children }: { children: ReactNode }): ReactNode {
  return (
    <h2 className="type-body font-semibold text-text-muted" {...pageChrome}>
      {children}
    </h2>
  );
}

type CollaboratorRowValue =
  | {
      readonly kind: "legion";
      readonly agent: IssueCollaboratorLegionAgent;
      readonly replacementTitle: string | undefined;
    }
  | { readonly kind: "agent"; readonly agent: IssueCollaboratorAgent }
  | { readonly kind: "person"; readonly person: IssueCollaboratorPerson };

/** Who worked the issue and when, then how: the collaborator stands in the row's `who` place
 *  with the time beside it, and how they worked the issue - or, for Legion's agent, the session
 *  that replaced it - in its status place. */
function Row({ value }: { value: CollaboratorRowValue }): ReactNode {
  const timeFactId = useId();
  const at =
    value.kind === "legion"
      ? value.agent.legion.started_at
      : value.kind === "agent"
        ? value.agent.last_at
        : value.person.last_at;
  const worked: NonNullable<IssueCollaboratorPerson["reasons"]> =
    value.kind === "legion"
      ? []
      : ((value.kind === "agent" ? value.agent.reasons : value.person.reasons) ?? []);
  const replacedBy = value.kind === "legion" ? value.agent.legion.replaced_by : null;
  return (
    <li className="min-w-0">
      <ItemRow className="border border-border bg-surface p-3 break-words">
        <RowGrid>
          <RowMetadata className="type-body text-text-muted">
            <div className="min-w-0 font-medium text-text" data-collaborator="">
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
                <span {...pageChrome}>{CONTROL_LABELS.collaborator_started}</span>{" "}
                <Timestamp at={value.agent.legion.started_at} describedBy={timeFactId} />
              </span>
            ) : at === null ? null : (
              <Timestamp at={at} describedBy={timeFactId} />
            )}
          </RowMetadata>
          {replacedBy === null && worked.length === 0 ? null : (
            <RowState className="type-body text-text-muted">
              {value.kind === "legion" && replacedBy !== null ? (
                <span data-replaced-by={replacedBy}>
                  <span {...pageChrome}>{CONTROL_LABELS.collaborator_replaced_by}</span>{" "}
                  <AgentName inline sessionId={replacedBy} storedTitle={value.replacementTitle} />
                </span>
              ) : null}
              {worked.length === 0 ? null : (
                <span {...pageChrome}>
                  {worked.map((reason) => REASON_WORDS[reason]).join(", ")}
                </span>
              )}
            </RowState>
          )}
        </RowGrid>
        <TimestampFact at={at} id={timeFactId} />
      </ItemRow>
    </li>
  );
}

/**
 * Everyone who worked the issue, running or not (`GET /issues/{key}/collaborators`): Legion's
 * agents by role, other agent sessions, and people. Each agent is an `AgentName` link to its live
 * conversation, its running state from the agents registry, so a replaced or stopped agent is one
 * click from the conversation it had; a person is their login as plain text, as everywhere.
 *
 * It is drawn in the People section of the issue page's one right-hand panel, behind that
 * section's own disclosure (`details-more.tsx`), where the nine-tab
 * page gave it a tab of its own. Each of its three lists is drawn 20 at a time with Show more
 * under it (`useListPages`), Legion's agents as one list across their roles. What a read answered
 * stays drawn when a later read fails, and no failure is said over it; the failure and its Retry
 * are drawn only while no read has answered.
 */
export function IssueCollaboratorList({
  issueKey,
  owner,
}: {
  issueKey: string;
  /** The control that opens the list, which the focus goes to when the list's Retry goes. */
  owner: RefObject<HTMLElement | null>;
}): ReactNode {
  const query = useQuery(issueCollaboratorsQuery(issueKey));
  // Each list's pages, which hold the box its entries are drawn in, where a press of its Show
  // more finds the first entry it drew.
  const legionPages = useListPages();
  const otherPages = useListPages<HTMLUListElement>();
  const peoplePages = useListPages<HTMLUListElement>();
  // The Retry the reader pressed goes with its line once the read lands, and the focus with it:
  // the focus goes to the control that opens the list rather than fall to the page, as Unpin in
  // Pinned hands it on (`IssuePins.tsx`). It is never disabled while it reads again, so a read
  // that fails again leaves the focus on it: Chromium drops the focus of a focused button that
  // turns disabled to the page. It reads busy then, and a press while the list is read joins
  // that read rather than ending it and sending another (`retryRead`).
  const retry = useRetryHandOff(() => owner.current);
  // The failure line stands in place of the loading line while the read stands failed
  // (`standsFailed`).
  const failure = standsFailed(query) ? (
    <DetailsErrorLine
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
        <p className="type-body text-text-muted" {...pageChrome}>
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
      {unavailable ? (
        <p className="type-body text-text-muted" role="status" {...pageChrome}>
          {STATE_LINES.legion_record_unreadable}
        </p>
      ) : null}
      {empty && !unavailable ? (
        <p className="type-body text-text-muted" {...pageChrome}>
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
              // A role the deployment defines has no word of the page's, so its list is titled
              // with its own name, as the collaborators tab titles it.
              const word = isLegionRole(role) ? ROLE_WORDS[role] : role;
              return (
                <section aria-label={word} className="space-y-2" key={role}>
                  <h3 className="type-meta font-semibold uppercase text-text-muted" {...pageChrome}>
                    {word}
                  </h3>
                  <ul className="space-y-2">
                    {entries.map((agent) => (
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
              );
            }
          )}
          {legionPages.more(
            sections.legion.reduce((count, { agents }) => count + agents.length, 0),
            (index) => legionPages.list.current?.querySelectorAll("li")[index]
          )}
        </section>
      )}
      {sections.others.length === 0 ? null : (
        <section aria-label={CONTROL_LABELS.collaborators_others} className="space-y-2">
          <SectionHeading>{CONTROL_LABELS.collaborators_others}</SectionHeading>
          <ul className="space-y-2" ref={otherPages.list}>
            {sections.others.slice(0, otherPages.drawn).map((agent) => (
              <Row key={agent.session_id} value={{ kind: "agent", agent }} />
            ))}
          </ul>
          {otherPages.more(sections.others.length)}
        </section>
      )}
      {sections.people.length === 0 ? null : (
        <section aria-label={CONTROL_LABELS.collaborators_people} className="space-y-2">
          <SectionHeading>{CONTROL_LABELS.collaborators_people}</SectionHeading>
          <ul className="space-y-2" ref={peoplePages.list}>
            {sections.people.slice(0, peoplePages.drawn).map((person) => (
              <Row key={person.login} value={{ kind: "person", person }} />
            ))}
          </ul>
          {peoplePages.more(sections.people.length)}
        </section>
      )}
    </section>
  );
}
