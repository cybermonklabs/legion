import type { StuckLine, StuckPull } from "@legion/contracts/dispatch-api-v2";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { Link, useParams } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import type { DispatchEvent } from "../../api/types";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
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
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { TIME_NOT_SPLIT } from "./ActivitySessionPage";
import type { IssueSessions, RoleSession, TimeByState } from "./activity-contract";
import {
  DetailSection,
  EventList,
  type EventRow,
  eventFilters,
  LINK,
  NotKnown,
  TimeSplit,
} from "./DetailParts";
import {
  activitySessionAddress,
  type DetailScope,
  projectOfKey,
  useDetailScope,
} from "./detail-address";
import { issuePullsQuery, issueSessionsQuery, issueStuckQuery } from "./detail-read";
import { roleWords, timeParts } from "./detail-words";

export function WaitWords({
  asOf,
  line,
}: {
  readonly asOf: number;
  readonly line: StuckLine;
}): ReactNode {
  const wait = line.waits_on;
  const actor = line.next_actor.label;
  const target = wait.url === null ? null : safeExternalHref(wait.url);
  return (
    <span data-wait-kind={wait.kind}>
      Waits for{" "}
      {target === null ? (
        <span className="font-semibold">{wait.label}</span>
      ) : (
        <a className={`font-semibold ${LINK}`} href={target} rel="noreferrer" target="_blank">
          {wait.label}
        </a>
      )}
      {wait.since === null || wait.since === undefined ? null : (
        <span title={exactWords(wait.since)}>
          {" "}
          since {clockWords(wait.since)}, {durationWords(asOf - Date.parse(wait.since))}
        </span>
      )}
      {actor === null || actor === undefined ? null : <span> · {actor}</span>}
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
  const newest = events.data?.pages[0]?.[0]?.created_at ?? issue.data?.updated_at;
  const title = issue.data?.title ?? row?.title ?? "";
  const status = issue.data?.status ?? row?.state;
  const asOf = Date.parse(scope.to);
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
          <WaitWords asOf={asOf} line={line} />
        ) : newest === undefined ? (
          stuck.isPending ? (
            ""
          ) : (
            <span className={textMutedOnCanvas}>No movement recorded</span>
          )
        ) : (
          <span title={exactWords(newest)}>
            Moved {durationWords(Math.max(0, Date.now() - Date.parse(newest)))} ago
          </span>
        )}
      </p>
    </header>
  );
}

function issueLanes(sessions: IssueSessions, scope: DetailScope): StripLane[] {
  const sessionScope = { ...scope, cut: sessions.observed_at };
  const lastOf = (at: string | null) => (at === null ? 0 : Date.parse(at));
  return [...sessions.items]
    .sort((a, b) => lastOf(b.last_event_at) - lastOf(a.last_event_at))
    .map((session) => ({
      buckets: session.activity,
      id: session.session_id,
      label: roleWords(session.role),
      lastEventAt: session.last_event_at,
      notKnown: session.activity_unknown?.detail ?? null,
      title: session.title ?? roleWords(session.role),
      to: activitySessionAddress(session.session_id, sessionScope),
    }));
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
  if (sessions.items.length === 0) {
    return sessions.total_unknown === null ? (
      <p className={`text-sm ${textMutedOnCanvas}`}>No agent worked on it in this window.</p>
    ) : (
      <NotKnown unknown={sessions.total_unknown} what="Agents" />
    );
  }
  const axis = stripAxis(sessions.window, sessions.bucket_ms, sessions.observed_at);
  return (
    <AgentLanes
      axis={axis}
      heightBy="subagents"
      label="Agents on this issue over time, now on the left"
      lanes={issueLanes(sessions, scope)}
    />
  );
}

function sessionsTime(sessions: IssueSessions) {
  const total: Record<string, number> = {};
  for (const session of sessions.items) {
    if (session.time_by_state === null) {
      return { time: null, unknown: session.time_by_state_unknown } as const;
    }
    for (const [state, ms] of Object.entries(session.time_by_state)) {
      total[state] = (total[state] ?? 0) + ms;
    }
  }
  return { time: total as TimeByState, unknown: null } as const;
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
  if (read.data.items.length === 0 && read.data.total_unknown !== null) {
    return <NotKnown unknown={read.data.total_unknown} what="Time" />;
  }
  const { time, unknown } = sessionsTime(read.data);
  if (time === null) return <NotKnown unknown={unknown} what="Time" />;
  return <TimeSplit missing={TIME_NOT_SPLIT} parts={timeParts(time)} />;
}

function agentHours(sessions: IssueSessions | undefined): string | undefined {
  if (sessions === undefined) return undefined;
  let ms = 0;
  for (const session of sessions.items) {
    if (session.active_ms === null) return undefined;
    ms += session.active_ms;
  }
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
    return <p className={`text-sm ${textMutedOnCanvas}`}>No pull request is credited to it.</p>;
  }
  const asOf = Date.parse(scope.to);
  return (
    <ol className="m-0 list-none p-0">
      {items.map((pull) => {
        const held = stuckPulls.get(`${pull.repo}#${pull.number}`);
        const href = safeExternalHref(
          held?.url ?? `https://github.com/${pull.repo}/pull/${pull.number}`
        );
        const name = `${pull.repo.split("/").at(-1) ?? pull.repo} #${pull.number}`;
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
              {held === undefined ? null : <WaitWords asOf={asOf} line={held.line} />}
            </span>
          </li>
        );
      })}
    </ol>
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
  readonly roles: ReadonlyMap<string, RoleSession>;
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
    return eventLines(read.data?.pages.flat() ?? [])
      .reverse()
      .map(
        ({ description, event }): EventRow => ({
          at: event.created_at,
          filters: eventFilters(
            event.type,
            event.actor.kind === "user",
            event.type !== "issue.updated" || event.payload.changed?.includes("status") === true
          ),
          id: String(event.id),
          what: (
            <ActivityLine
              description={plainDescription(event, description)}
              event={event}
              issueKey={issueKey}
            />
          ),
          who: <EventActor actor={event.actor} roles={roles} scope={scope} />,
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
  return <EventList empty="No events of this kind." rows={rows} />;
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
