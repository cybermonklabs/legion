import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link, useParams } from "react-router-dom";

import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { AgentLanes, type StripLane } from "../activity-strip/AgentLanes";
import { stripAxis } from "../activity-strip/strip-axis";
import { clockWords, dayClockWords, durationWords, exactWords } from "../activity-strip/time-words";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import type { SessionDetail, SessionToolCall } from "./activity-contract";
import { DetailSection, EventList, LINK, markRows, NotKnown, TimeSplit } from "./DetailParts";
import {
  activityIssueAddress,
  activitySessionAddress,
  type DetailScope,
  useDetailScope,
} from "./detail-address";
import { sessionActivityQuery } from "./detail-read";
import { agentNowWords, countWords, roleWords, timeParts } from "./detail-words";

export const TIME_NOT_SPLIT = "Builds, CI, queue and people: not split yet";

function sessionLanes(detail: SessionDetail, scope: DetailScope): StripLane[] {
  const own: StripLane = {
    buckets: detail.activity,
    endedAt: detail.ended_at,
    id: detail.session_id,
    label: roleWords(detail.role ?? detail.worker_role),
    lastEventAt: detail.last_event_at,
    notKnown: detail.activity_unknown?.detail ?? null,
    title: detail.title ?? undefined,
  };
  const subagents = detail.subagents.map(
    (agent): StripLane => ({
      buckets: agent.activity,
      endedAt: agent.ended_at,
      id: agent.session_id,
      label: roleWords(agent.role),
      lastEventAt: agent.last_event_at,
      notKnown: agent.activity_unknown?.detail ?? null,
      title: agent.title ?? undefined,
      to: activitySessionAddress(agent.session_id, { ...scope, cut: detail.observed_at }),
    })
  );
  return [own, ...subagents];
}

function callWords(call: SessionToolCall): string {
  if (call.is_error === true) {
    return call.exit_code === null ? "failed" : `failed, exit ${call.exit_code}`;
  }
  if (call.ended_at === null) return "still running";
  return "";
}

function ToolCalls({ detail }: { readonly detail: SessionDetail }): ReactNode {
  if (detail.longest_tool_calls_unknown !== null && detail.longest_tool_calls.length === 0) {
    return <NotKnown unknown={detail.longest_tool_calls_unknown} what="Tool calls" />;
  }
  if (detail.longest_tool_calls.length === 0) {
    return <p className={`text-sm ${textMutedOnCanvas}`}>No tool calls in this window.</p>;
  }
  return (
    <ol className="m-0 list-none p-0">
      {detail.longest_tool_calls.map((call) => (
        <li
          className="grid grid-cols-[minmax(0,1fr)_4rem_3rem] items-baseline gap-x-3 border-t border-line py-1 text-sm sm:grid-cols-[minmax(0,14rem)_4rem_3rem_minmax(0,1fr)]"
          key={call.call_id}
        >
          <span className="min-w-0 truncate font-medium">{call.tool ?? "Tool not named"}</span>
          <span className="text-right font-semibold tabular-nums">
            {call.duration_ms === null ? "?" : durationWords(call.duration_ms)}
          </span>
          {call.started_at === null ? (
            <span />
          ) : (
            <time
              className={`tabular-nums ${textMutedOnCanvas}`}
              dateTime={call.started_at}
              title={exactWords(call.started_at)}
            >
              {clockWords(call.started_at)}
            </time>
          )}
          <span className="min-w-0 truncate text-attention max-sm:col-span-3">
            {callWords(call)}
          </span>
        </li>
      ))}
    </ol>
  );
}

function Compactions({ detail }: { readonly detail: SessionDetail }): ReactNode {
  const rows = detail.compactions ?? [];
  if (detail.compactions === null || (rows.length === 0 && detail.compactions_unknown !== null)) {
    return <NotKnown unknown={detail.compactions_unknown} what="Compactions" />;
  }
  if (rows.length === 0) {
    return <p className={`text-sm ${textMutedOnCanvas}`}>None in this window.</p>;
  }
  return (
    <p className="text-sm">
      {countWords(rows.length, "compaction", "compactions")}:{" "}
      {rows.map((row, index) => (
        <span key={row.id}>
          {index === 0 ? "" : ", "}
          <time dateTime={row.at} title={exactWords(row.at)}>
            {clockWords(row.at)}
          </time>
        </span>
      ))}
    </p>
  );
}

function Skills({ detail }: { readonly detail: SessionDetail }): ReactNode {
  const names = [...new Set((detail.skills ?? []).map((skill) => skill.name))].sort();
  if (names.length === 0) return null;
  return (
    <DetailSection title="Skills read">
      <p className="text-sm">{names.join(", ")}</p>
    </DetailSection>
  );
}

function SessionHead({
  detail,
  scope,
}: {
  readonly detail: SessionDetail;
  readonly scope: DetailScope;
}): ReactNode {
  const role = roleWords(detail.role ?? detail.worker_role);
  const now = agentNowWords({
    endedAt: detail.ended_at,
    lastEventAt: detail.last_event_at,
    now: detail.now,
    observedAt: detail.observed_at,
  });
  return (
    <header className="min-w-0">
      <h1 className="truncate text-xl font-semibold" title={detail.title ?? role}>
        {role}
        {detail.title === null ? null : (
          <span className={`font-normal ${textMutedOnCanvas}`}> · {detail.title}</span>
        )}
      </h1>
      <p className="mt-1 flex flex-wrap gap-x-2 text-sm" data-session-now={now}>
        {detail.issues.map((key) => (
          <Link className={LINK} key={key} to={activityIssueAddress(key, scope)}>
            {key}
          </Link>
        ))}
        {detail.started_at === null ? null : (
          <span title={exactWords(detail.started_at)}>
            · started {dayClockWords(detail.started_at)}
          </span>
        )}
        <span className="font-semibold">· {now}</span>
      </p>
    </header>
  );
}

function SessionBody({
  detail,
  scope,
}: {
  readonly detail: SessionDetail;
  readonly scope: DetailScope;
}): ReactNode {
  const axis = stripAxis(detail.window, detail.bucket_ms, detail.observed_at);
  return (
    <>
      <SessionHead detail={detail} scope={scope} />
      <DetailSection
        aside={`${dayClockWords(detail.window.from)} to ${dayClockWords(axis.end)}`}
        title="Now and the last hours"
      >
        <AgentLanes
          axis={axis}
          heightBy="subagents"
          label="This session and its subagents over time, now on the left"
          lanes={sessionLanes(detail, scope)}
        />
        {detail.subagents_unknown === null ? null : (
          <p className={`mt-1 text-xs ${textMutedOnCanvas}`}>
            Subagents not known: {detail.subagents_unknown.detail}
          </p>
        )}
      </DetailSection>
      <DetailSection title="Where the time went">
        {detail.time_by_state === null ? (
          <NotKnown unknown={detail.time_by_state_unknown} what="Time" />
        ) : (
          <TimeSplit missing={TIME_NOT_SPLIT} parts={timeParts(detail.time_by_state)} />
        )}
      </DetailSection>
      <DetailSection title="Longest tool calls">
        <ToolCalls detail={detail} />
      </DetailSection>
      <DetailSection title="Compactions">
        <Compactions detail={detail} />
      </DetailSection>
      <DetailSection title="Events">
        {detail.events.length === 0 && detail.events_unknown !== null ? (
          <NotKnown unknown={detail.events_unknown} what="Events" />
        ) : (
          <EventList empty="No events of this kind." rows={markRows(detail.events)} />
        )}
      </DetailSection>
      <Skills detail={detail} />
    </>
  );
}

export function ActivitySessionPage(): ReactNode {
  const { id = "" } = useParams();
  const scope = useDetailScope("");
  const read = useQuery(sessionActivityQuery(id, scope));
  useDocumentTitle("Session · Activity · Dispatch");
  if (scope.project === "") {
    return (
      <p className={`text-sm ${textMutedOnCanvas}`}>
        This address names no project. Open the session from its issue.
      </p>
    );
  }
  if (read.isPending) return <LoadingLine>Loading the session…</LoadingLine>;
  if (read.isError) {
    return (
      <QueryError
        error={read.error}
        message="Could not load the session."
        onRetry={() => read.refetch()}
        retrying={read.fetchStatus !== "idle"}
      />
    );
  }
  return (
    <article aria-label="Session activity" className="min-w-0 pb-12" data-testid="activity-session">
      <SessionBody detail={read.data} scope={scope} />
    </article>
  );
}
