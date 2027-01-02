import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link, useParams } from "react-router-dom";

import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { TruncatedText } from "../../components/TruncatedText";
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
import {
  activeBuckets,
  agentCountWords,
  countWords,
  endedOf,
  endWords,
  laneBuckets,
  lastStepWords,
  roleWords,
  sentenceCase,
  timeParts,
} from "./detail-words";

function sessionName(detail: SessionDetail): string {
  return detail.role === null && detail.agent_name !== ""
    ? sentenceCase(detail.agent_name)
    : roleWords(detail.role);
}

const NO_AGENT_DATA = "No agent data in this window";

function sessionLanes(detail: SessionDetail, scope: DetailScope): StripLane[] {
  const notKnown = (startedAt: string | null) =>
    detail.spans_unknown?.detail ?? (startedAt === null ? NO_AGENT_DATA : null);
  const own: StripLane = {
    buckets: laneBuckets(detail.activity, activeBuckets(detail.subagents)),
    endedAt: endedOf(detail)?.at ?? null,
    id: detail.session_id,
    label: sessionName(detail),
    lastEventAt: detail.last_event_at,
    notKnown: notKnown(detail.started_at),
    title: detail.title ?? undefined,
    unitWords: agentCountWords,
  };
  const subagentScope = { ...scope, cut: detail.observed_at };
  const subagents = detail.subagents.map(
    (agent): StripLane => ({
      buckets: laneBuckets(agent.activity),
      id: agent.session_id,
      label: agent.agent_name === "" ? "Subagent" : sentenceCase(agent.agent_name),
      lastEventAt: agent.last_event_at,
      notKnown: notKnown(agent.started_at),
      to: activitySessionAddress(agent.session_id, subagentScope),
      unitWords: agentCountWords,
    })
  );
  return [own, ...subagents];
}

function callWords(call: SessionToolCall): string {
  if (call.is_error) return call.error_type === "" ? "failed" : `failed: ${call.error_type}`;
  return call.wait_kind === "" ? "" : "waited";
}

function ToolCalls({ detail }: { readonly detail: SessionDetail }): ReactNode {
  if (detail.spans_unknown !== null) {
    return <NotKnown unknown={detail.spans_unknown} what="Tool calls" />;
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
          <TruncatedText className="min-w-0 font-medium" title={call.tool}>
            {call.tool}
          </TruncatedText>
          <span className="text-right font-semibold tabular-nums">
            {durationWords(call.duration_ms)}
          </span>
          <time
            className={`tabular-nums ${textMutedOnCanvas}`}
            dateTime={call.started_at}
            title={exactWords(call.started_at)}
          >
            {clockWords(call.started_at)}
          </time>
          <TruncatedText
            className={`min-w-0 max-sm:col-span-3 ${call.is_error ? "text-attention" : textMutedOnCanvas}`}
            title={callWords(call)}
          >
            {callWords(call)}
          </TruncatedText>
        </li>
      ))}
    </ol>
  );
}

function Compactions({ detail }: { readonly detail: SessionDetail }): ReactNode {
  const rows = detail.compactions;
  if (detail.spans_unknown !== null) {
    return <NotKnown unknown={detail.spans_unknown} what="Compactions" />;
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

function SessionHead({
  detail,
  scope,
}: {
  readonly detail: SessionDetail;
  readonly scope: DetailScope;
}): ReactNode {
  const role = sessionName(detail);
  const ended = endedOf(detail);
  const step = detail.last_step;
  const stepWords = lastStepWords(step, detail.last_event_at, detail.observed_at);
  const issueScope = { ...scope, cut: detail.observed_at };
  return (
    <header className="min-w-0">
      <h1 className="truncate text-xl font-semibold" title={detail.title ?? role}>
        {role}
        {detail.title === null ? null : (
          <span className={`font-normal ${textMutedOnCanvas}`}> · {detail.title}</span>
        )}
      </h1>
      <p className="mt-1 flex flex-wrap gap-x-2 text-sm" data-session-now={stepWords}>
        {detail.issues.map((issue) => (
          <Link
            className={LINK}
            key={issue.key}
            title={issue.title}
            to={activityIssueAddress(issue.key, issueScope)}
          >
            {issue.key}
          </Link>
        ))}
        {detail.started_at === null ? null : (
          <span title={exactWords(detail.started_at)}>
            · started {dayClockWords(detail.started_at)}
          </span>
        )}
        {ended === null ? null : (
          <span className="font-semibold" title={exactWords(ended.at)}>
            · {endWords(ended)}
          </span>
        )}
        <span
          className={ended === null ? "font-semibold" : undefined}
          title={
            step === null ? undefined : `${step.kind === "tool" ? "Tool" : "Model"}: ${step.name}`
          }
        >
          · {stepWords}
        </span>
        {step?.is_error === true ? (
          <span className="font-semibold text-attention">
            · failed{step.error_type === "" ? "" : `: ${step.error_type}`}
          </span>
        ) : null}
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
          label="This session and its subagents over time, now on the left"
          lanes={sessionLanes(detail, scope)}
        />
      </DetailSection>
      <DetailSection title="Where the time went">
        {detail.spans_unknown !== null ? (
          <NotKnown unknown={detail.spans_unknown} what="Time" />
        ) : detail.time_by_part === null ? (
          <p className={`text-sm ${textMutedOnCanvas}`}>No agent data in this window.</p>
        ) : (
          <TimeSplit parts={timeParts(detail.time_by_part)} />
        )}
      </DetailSection>
      <DetailSection title="Longest tool calls">
        <ToolCalls detail={detail} />
      </DetailSection>
      <DetailSection title="Compactions">
        <Compactions detail={detail} />
      </DetailSection>
      <DetailSection title="Events">
        <EventList chips={false} empty="No events in this window." rows={markRows(detail.events)} />
      </DetailSection>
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
