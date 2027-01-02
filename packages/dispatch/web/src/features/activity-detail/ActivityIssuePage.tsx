import type { StuckLine, StuckPull } from "@legion/contracts/dispatch-api-v2";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { Link, useParams } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import type { DispatchEvent } from "../../api/types";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { TruncatedText } from "../../components/TruncatedText";
import { safeExternalHref } from "../../lib/external-href";
import { statusText } from "../../lib/issue-status";
import { textMutedOnCanvas } from "../../theme/classes";
import { ActivityLine } from "../activity/ActivityLine";
import { issueEventsQuery } from "../activity/ActivityTab";
import { eventLines } from "../activity/activity-model";
import type { SentencePart } from "../activity/SentenceParts";
import { AgentLanes, type StripLane } from "../activity-strip/AgentLanes";
import { stripAxis } from "../activity-strip/strip-axis";
import {
  clockWords,
  dayClockWords,
  durationWords,
  exactWords,
  hoursWords,
} from "../activity-strip/time-words";
import { AgentName } from "../refs/AgentName";
import { ReferenceLink } from "../refs/ReferenceLink";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import type { IssueAgent, IssueSessions, SubagentSum } from "./activity-contract";
import {
  DetailSection,
  EventList,
  type EventRow,
  eventFilters,
  isMovement,
  LINK,
  NotKnown,
  TimeSplit,
} from "./DetailParts";
import {
  activityIssueAddress,
  activitySessionAddress,
  type DetailScope,
  projectOfKey,
  useDetailScope,
} from "./detail-address";
import { issuePullsQuery, issueSessionsQuery, issueStuckQuery } from "./detail-read";
import {
  addTimes,
  agentCountWords,
  countWords,
  endedOf,
  laneBuckets,
  roleWords,
  subagentNames,
  subagentWords,
  timeParts,
} from "./detail-words";

function WaitTarget({
  scope,
  wait,
}: {
  readonly scope: DetailScope;
  readonly wait: StuckLine["waits_on"];
}): ReactNode {
  const look = `font-semibold ${LINK}`;
  if (wait.ask !== null && wait.issue !== null) {
    return (
      <ReferenceLink
        className={look}
        label={wait.label}
        reference={`dispatch://${wait.issue}/ask/${wait.ask}`}
      />
    );
  }
  if (wait.session !== null && wait.kind === "agent") {
    return (
      <Link className={look} to={activitySessionAddress(wait.session, scope)}>
        {wait.label}
      </Link>
    );
  }
  const url = wait.url === null ? null : safeExternalHref(wait.url);
  if (url !== null) {
    return (
      <a className={look} href={url} rel="noreferrer" target="_blank">
        {wait.label}
      </a>
    );
  }
  if (wait.issue !== null) {
    return (
      <Link className={look} to={activityIssueAddress(wait.issue, scope)}>
        {wait.label}
      </Link>
    );
  }
  return <span className="font-semibold">{wait.label}</span>;
}

export function WaitWords({
  asOf,
  line,
  scope,
  subject,
}: {
  readonly asOf: number;
  readonly line: StuckLine;
  readonly scope: DetailScope;
  readonly subject?: ReactNode;
}): ReactNode {
  const wait = line.waits_on;
  const actor = line.next_actor.label;
  return (
    <span data-wait-kind={wait.kind}>
      {subject === undefined ? "Waits for " : <>{subject} waits for </>}
      <WaitTarget scope={scope} wait={wait} />
      {wait.since === null ? (
        wait.since_unknown === null ? null : (
          <span className={textMutedOnCanvas} title={wait.since_unknown.detail}>
            {" "}
            since a time not recorded
          </span>
        )
      ) : (
        <span title={exactWords(wait.since)}>
          {" "}
          since {clockWords(wait.since)},{" "}
          <span className="whitespace-nowrap">{durationWords(asOf - Date.parse(wait.since))}</span>
        </span>
      )}
      {actor === null ? null : (
        <>
          {" · "}
          <TruncatedText className="inline-block max-w-full align-bottom" title={actor}>
            {actor}
          </TruncatedText>
        </>
      )}
    </span>
  );
}

function pullName(pull: { readonly number: number; readonly repo: string }): string {
  return `${pull.repo.split("/").at(-1) ?? pull.repo} #${pull.number}`;
}

function MovedWords({
  asOf,
  events,
}: {
  readonly asOf: number;
  readonly events: readonly DispatchEvent[];
}): ReactNode {
  const moved = events.find(
    (event) => isMovement(event) && Date.parse(event.created_at) <= asOf
  )?.created_at;
  if (moved === undefined) {
    return <span className={textMutedOnCanvas}>No movement recorded</span>;
  }
  return (
    <span title={exactWords(moved)}>
      Moved {durationWords(Math.max(0, asOf - Date.parse(moved)))} ago
    </span>
  );
}

function IssueHead({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const issue = useQuery(issueQuery(issueKey));
  const stuck = useQuery(issueStuckQuery(issueKey, scope));
  const events = useInfiniteQuery(issueEventsQuery(issueKey));
  const row = stuck.data?.items.find((item) => item.key === issueKey);
  const line = row?.stuck?.line ?? null;
  const pull = line === null ? row?.stuck?.pulls[0] : undefined;
  const title = issue.data?.title ?? row?.title ?? "";
  const status = issue.data?.status ?? row?.state;
  const asOf = Date.parse(stuck.data?.stuck?.as_of ?? scope.to);
  return (
    <header className="min-w-0">
      <div className="flex min-w-0 flex-wrap items-baseline gap-x-3">
        <h1 className="min-w-0 max-w-full truncate text-xl font-semibold" title={title}>
          {issueKey} <span className="font-normal">{title}</span>
        </h1>
        {status === undefined ? null : (
          <span className="text-sm font-semibold">{statusText(status)}</span>
        )}
        <Link className={`text-sm ${LINK}`} to={`/issues/${encodeURIComponent(issueKey)}`}>
          Open in Dispatch
        </Link>
      </div>
      <p className="mt-1 text-sm" data-testid="activity-issue-wait">
        {line !== null ? (
          <WaitWords asOf={asOf} line={line} scope={scope} />
        ) : pull !== undefined ? (
          <WaitWords asOf={asOf} line={pull.line} scope={scope} subject={pullName(pull)} />
        ) : stuck.isPending || events.isPending ? (
          ""
        ) : (
          <MovedWords asOf={asOf} events={events.data?.pages.flat() ?? []} />
        )}
      </p>
    </header>
  );
}

const NO_AGENT_DATA = "No agent data in this window";

function parentUnknownLane(sum: SubagentSum): StripLane {
  return {
    buckets: laneBuckets([], sum.activity),
    id: "subagents-parent-unknown",
    label: `Other ${subagentWords(sum.count)}`,
    title: subagentNames(sum.by_name),
    unitWords: (span) => subagentWords(span.units),
  };
}

function issueLanes(sessions: IssueSessions, scope: DetailScope): StripLane[] {
  const sessionScope = { ...scope, cut: sessions.observed_at };
  const lastOf = (at: string | null) => (at === null ? 0 : Date.parse(at));
  const lanes = [...sessions.items]
    .sort((a, b) => lastOf(b.last_event_at) - lastOf(a.last_event_at))
    .map(
      (agent): StripLane => ({
        buckets: laneBuckets(agent.activity, agent.subagents.activity),
        endedAt: endedOf(agent)?.at ?? null,
        id: agent.session_id,
        label: roleWords(agent.role),
        lastEventAt: agent.last_event_at,
        notKnown:
          sessions.spans_unknown?.detail ?? (agent.started_at === null ? NO_AGENT_DATA : null),
        title: agent.title ?? roleWords(agent.role),
        to: activitySessionAddress(agent.session_id, sessionScope),
        unitWords: agentCountWords,
      })
    );
  const other = sessions.subagents_parent_unknown;
  return other === null || other.count === 0 ? lanes : [...lanes, parentUnknownLane(other)];
}

function IssueLanes({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const read = useQuery(issueSessionsQuery(issueKey, scope));
  if (read.isPending) return <LoadingLine>Loading the agents…</LoadingLine>;
  if (read.isError) {
    return (
      <QueryError
        error={read.error}
        message="Could not load the agents."
        onRetry={() => read.refetch()}
        retrying={read.fetchStatus !== "idle"}
      />
    );
  }
  const sessions = read.data;
  const lanes = issueLanes(sessions, scope);
  if (lanes.length === 0) {
    return sessions.spans_unknown === null ? (
      <p className={`text-sm ${textMutedOnCanvas}`}>No agent worked on it in this window.</p>
    ) : (
      <NotKnown unknown={sessions.spans_unknown} what="Agent data" />
    );
  }
  const axis = stripAxis(sessions.window, sessions.bucket_ms, sessions.observed_at);
  return (
    <AgentLanes axis={axis} label="Agents on this issue over time, now on the left" lanes={lanes} />
  );
}

function issueTime(sessions: IssueSessions) {
  return addTimes([
    ...sessions.items.flatMap((agent) => [agent.time_by_part, agent.subagents.time_by_part]),
    sessions.subagents_parent_unknown?.time_by_part ?? null,
  ]);
}

function IssueTime({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const read = useQuery(issueSessionsQuery(issueKey, scope));
  if (read.isPending) return <LoadingLine>Loading the time…</LoadingLine>;
  if (read.isError) {
    return (
      <QueryError
        error={read.error}
        message="Could not load the time."
        onRetry={() => read.refetch()}
        retrying={read.fetchStatus !== "idle"}
      />
    );
  }
  if (read.data.spans_unknown !== null) {
    return <NotKnown unknown={read.data.spans_unknown} what="Time" />;
  }
  const time = issueTime(read.data);
  if (time === null) return <p className={`text-sm ${textMutedOnCanvas}`}>{NO_AGENT_DATA}.</p>;
  return <TimeSplit parts={timeParts(time)} />;
}

function agentHours(sessions: IssueSessions | undefined): string | undefined {
  if (sessions === undefined || sessions.spans_unknown !== null) return undefined;
  const ms = issueTime(sessions)?.active_ms ?? 0;
  return ms === 0 ? undefined : `${hoursWords(ms)} of agent work`;
}

const PULL_STATES: Readonly<Record<string, string>> = {
  closed: "Closed",
  merged: "Merged",
  open: "Open",
};

function PullLines({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const pulls = useQuery(issuePullsQuery(issueKey));
  const stuck = useQuery(issueStuckQuery(issueKey, scope));
  if (pulls.isPending) return <LoadingLine>Loading the pull requests…</LoadingLine>;
  if (pulls.isError) {
    return (
      <QueryError
        error={pulls.error}
        message="Could not load the pull requests."
        onRetry={() => pulls.refetch()}
        retrying={pulls.fetchStatus !== "idle"}
      />
    );
  }
  const stuckPulls = new Map<string, StuckPull>();
  for (const item of stuck.data?.items ?? []) {
    for (const pull of item.stuck?.pulls ?? []) stuckPulls.set(`${pull.repo}#${pull.number}`, pull);
  }
  const items = pulls.data.items ?? [];
  if (items.length === 0) {
    return <p className={`text-sm ${textMutedOnCanvas}`}>No pull requests.</p>;
  }
  const asOf = Date.parse(stuck.data?.stuck?.as_of ?? scope.to);
  const more = (pulls.data.total ?? items.length) - items.length;
  return (
    <>
      <ol className="m-0 list-none p-0">
        {items.map((pull) => {
          const held = stuckPulls.get(`${pull.repo}#${pull.number}`);
          const href = safeExternalHref(
            held?.url ?? `https://github.com/${pull.repo}/pull/${pull.number}`
          );
          const name = pullName(pull);
          return (
            <li
              className="grid grid-cols-[minmax(0,1fr)_auto] items-baseline gap-x-3 border-t border-line py-1.5 text-sm sm:grid-cols-[minmax(0,18rem)_5rem_minmax(0,1fr)]"
              data-pull={`${pull.repo}#${pull.number}`}
              key={`${pull.repo}#${pull.number}`}
            >
              <span className="min-w-0 truncate" title={held?.title ?? name}>
                {href === null ? (
                  name
                ) : (
                  <a className={LINK} href={href} rel="noreferrer" target="_blank">
                    {name}
                  </a>
                )}
                {held?.title === null || held?.title === undefined ? null : (
                  <span className={textMutedOnCanvas}> {held.title}</span>
                )}
              </span>
              <span className="font-semibold">{PULL_STATES[pull.state] ?? pull.state}</span>
              <span className="min-w-0 max-sm:col-span-2">
                {held === undefined ? null : (
                  <WaitWords asOf={asOf} line={held.line} scope={scope} />
                )}
              </span>
            </li>
          );
        })}
      </ol>
      {more > 0 ? (
        <p className={`mt-1 text-xs ${textMutedOnCanvas}`}>
          {countWords(more, "more pull request", "more pull requests")} not shown
        </p>
      ) : null}
    </>
  );
}

const QUOTE_CHARS = 140;

function plainDescription(
  event: DispatchEvent,
  description: readonly SentencePart[]
): readonly SentencePart[] {
  if (event.type === "issue.updated" && event.payload.changed?.includes("status") === true) {
    return [`moved it to ${statusText(event.payload.status)}`];
  }
  if (event.type !== "comment.created" || event.payload.ask_id !== null) return description;
  const line = (event.payload.body ?? "").trim().split("\n")[0] ?? "";
  if (line === "") return description;
  const quote = line.length > QUOTE_CHARS ? `${line.slice(0, QUOTE_CHARS - 1)}…` : line;
  return [...description, `: “${quote}”`];
}

function EventActor({
  actor,
  roles,
  scope,
}: {
  readonly actor: DispatchEvent["actor"];
  readonly roles: ReadonlyMap<string, IssueAgent>;
  readonly scope: DetailScope;
}): ReactNode {
  const session = actor.kind === "session" ? roles.get(actor.id) : undefined;
  if (session === undefined) return <AgentName actor={actor} inline />;
  return (
    <Link
      className={LINK}
      title={session.title ?? undefined}
      to={activitySessionAddress(session.session_id, scope)}
    >
      {roleWords(session.role)}
    </Link>
  );
}

function IssueEvents({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const read = useInfiniteQuery(issueEventsQuery(issueKey));
  const sessions = useQuery(issueSessionsQuery(issueKey, scope));
  const rows = useMemo(() => {
    const roles = new Map(sessions.data?.items.map((session) => [session.session_id, session]));
    const sessionScope =
      sessions.data === undefined ? scope : { ...scope, cut: sessions.data.observed_at };
    return eventLines(read.data?.pages.flat() ?? [])
      .reverse()
      .map(
        ({ description, event }): EventRow => ({
          at: event.created_at,
          filters: eventFilters(
            event.type,
            event.actor.kind === "user",
            event.type === "issue.updated" && event.payload.changed?.includes("status") === true
          ),
          id: String(event.id),
          what: (
            <ActivityLine
              description={plainDescription(event, description)}
              event={event}
              issueKey={issueKey}
            />
          ),
          who: <EventActor actor={event.actor} roles={roles} scope={sessionScope} />,
        })
      );
  }, [issueKey, read.data, scope, sessions.data]);
  if (read.isPending) return <LoadingLine>Loading the events…</LoadingLine>;
  if (read.isError) {
    return (
      <QueryError
        error={read.error}
        message="Could not load the events."
        onRetry={() => read.refetch()}
        retrying={read.fetchStatus !== "idle"}
      />
    );
  }
  return (
    <EventList
      empty="No events of this kind."
      more={
        read.hasNextPage
          ? { busy: read.isFetchingNextPage, onMore: () => void read.fetchNextPage() }
          : undefined
      }
      rows={rows}
    />
  );
}

export function ActivityIssuePage(): ReactNode {
  const { key = "" } = useParams();
  const scope = useDetailScope(projectOfKey(key));
  const sessions = useQuery(issueSessionsQuery(key, scope));
  useDocumentTitle(`${key} · Activity · Dispatch`);
  return (
    <article aria-label="Issue activity" className="min-w-0 pb-12" data-testid="activity-issue">
      <IssueHead issueKey={key} scope={scope} />
      <DetailSection
        aside={`${dayClockWords(scope.from)} to ${dayClockWords(scope.to)}`}
        title="Now and the last hours"
      >
        <IssueLanes issueKey={key} scope={scope} />
      </DetailSection>
      <DetailSection aside={agentHours(sessions.data)} title="Where the time went">
        <IssueTime issueKey={key} scope={scope} />
      </DetailSection>
      <DetailSection title="Pull requests">
        <PullLines issueKey={key} scope={scope} />
      </DetailSection>
      <DetailSection title="Events">
        <IssueEvents issueKey={key} scope={scope} />
      </DetailSection>
    </article>
  );
}
