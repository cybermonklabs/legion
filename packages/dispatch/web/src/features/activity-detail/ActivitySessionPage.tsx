import { type UseQueryResult, useQueries, useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode, useMemo } from "react";
import { Link, useParams } from "react-router-dom";
import type { DispatchEvent } from "../../api/types";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { ActivityChart } from "../activity-strip/ActivityChart";
import type { ChartMark, ChartRow, ChartState } from "../activity-strip/chart-model";
import { type DesignTone, TONE_TEXT } from "../activity-strip/design-tone";
import {
  agoWords,
  dollarWords,
  figureWords,
  hoursFigure,
  pluralWords,
  roleName,
  spanWords,
  utcClock,
  utcDay,
  utcDayClock,
  whenWords,
} from "../activity-strip/design-words";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import type { SessionDetail, TimelineMark } from "./activity-contract";
import { DetailCard, LongestCalls, rowsMax, TimeLegend, TimeRows, ToolRows } from "./DetailCards";
import {
  activityIssueAddress,
  type DetailScope,
  projectOfKey,
  useDetailIssue,
  useDetailScope,
} from "./detail-address";
import {
  issueRecordQuery,
  issueSessionsQuery,
  markEventsQuery,
  sessionActivityQuery,
} from "./detail-read";
import { EventLog } from "./EventLog";
import type { LogEntry, LogWords } from "./event-log-model";
import { dispatchEventWords, markWords } from "./event-words";
import {
  AT_WORK_MS,
  agentNames,
  type CheckResult,
  checkResults,
  compactionTimes,
  endedOf,
  eventsUntil,
  noStepWords,
  resultDots,
  subagentCounts,
  subagentState,
  sumTimes,
  timeOf,
  workBuckets,
  workSplit,
} from "./issue-facts";

const MARK_EVENT = /^dispatch-(\d+)$/;

const DISPATCH_LINK = "dispatch://";

function sessionName(detail: SessionDetail): string {
  return detail.role === null && detail.agent_name !== null && detail.agent_name !== ""
    ? detail.agent_name
    : roleName(detail.role);
}

interface SessionFacts {
  readonly atWork: boolean;
  readonly end: number | null;
  readonly failed: boolean;
  readonly failedChecks: readonly string[];
  readonly last: number | null;
  readonly name: string;
  readonly open: boolean;
  readonly results: readonly CheckResult[];
  readonly start: number | null;
  readonly stop: number | null;
  readonly unknown: boolean;
}

function sessionFacts(
  detail: SessionDetail,
  events: readonly DispatchEvent[],
  name: string
): SessionFacts {
  const now = Date.parse(detail.observed_at);
  const last = timeOf(detail.last_step?.at);
  const ended = endedOf(detail);
  const open = detail.alive === true;
  const unknown = detail.alive === null;
  const atWork = (open || unknown) && last !== null && now - last < AT_WORK_MS;
  const checks = checkResults(events, detail.session_id, now);
  const stop = ended === null ? null : timeOf(ended.at);
  return {
    atWork,
    end: stop ?? (open || atWork ? null : last),
    failed: checks.failed.length > 0,
    failedChecks: checks.failed,
    last,
    name,
    open,
    results: checks.results,
    start: timeOf(detail.started_at) ?? timeOf(detail.claimed_at),
    stop,
    unknown,
  };
}

function EndLine({
  detail,
  facts,
}: {
  readonly detail: SessionDetail;
  readonly facts: SessionFacts;
}): ReactNode {
  const now = Date.parse(detail.observed_at);
  let tone: DesignTone = "plain";
  let lead = "Stopped";
  const rest: string[] = [];
  if (detail.spans_unknown !== null) rest.push("no agent data");
  if (facts.atWork) {
    tone = "work";
    lead = "At work";
    if (facts.last !== null) {
      rest.push(`last step ${agoWords(Math.max(60_000, now - facts.last))} ago`);
    }
  } else if (facts.open || facts.unknown) {
    tone = facts.open ? "still" : "plain";
    lead = facts.open ? "Open, quiet" : "Quiet";
    rest.push(
      facts.last === null
        ? noStepWords(detail)
        : `last step ${utcDayClock(facts.last)} (${agoWords(now - facts.last)} ago)`
    );
    if (facts.unknown) rest.push("no record of its end");
  } else {
    tone = facts.failed ? "bad" : "plain";
    lead = facts.failed ? "Failed" : "Stopped";
    rest.push(
      facts.last === null ? noStepWords(detail) : `last step ${whenWords(facts.last, now)}`
    );
    if (facts.stop !== null) {
      const sameDay = facts.last !== null && utcDay(facts.stop) === utcDay(facts.last);
      rest.push(
        `session ended ${sameDay ? utcClock(facts.stop) : whenWords(facts.stop, now)} (${agoWords(now - facts.stop)} ago)`
      );
    }
    if (facts.failed) rest.push(`checks failed: ${facts.failedChecks.join(", ")}`);
  }
  const step = detail.last_step;
  return (
    <p
      className="m-0 my-2 text-sm leading-prose [overflow-wrap:anywhere]"
      data-testid="activity-session-end"
      title={
        step === null
          ? undefined
          : `last step: ${step.kind === "tool" ? "tool" : "model"} ${step.name}`
      }
    >
      <b className={`font-semibold ${TONE_TEXT[tone]}`}>{lead}</b>
      {[...new Set(rest)].map((part) => (
        <Fragment key={part}> · {part}</Fragment>
      ))}
    </p>
  );
}

function countParts(detail: SessionDetail, facts: SessionFacts): ReactNode[] {
  const now = Date.parse(detail.observed_at);
  const windowStart = Date.parse(detail.window.from);
  const parts: ReactNode[] = [];
  const claimed = timeOf(detail.claimed_at);
  const before = (claimed ?? facts.start ?? now) < windowStart;
  const end = facts.end;
  if (before) {
    const since = utcDay(claimed ?? facts.start ?? windowStart);
    parts.push(end === null ? `open since ${since}` : `ran from ${since} to ${utcDayClock(end)}`);
  } else if (facts.start !== null) {
    const to =
      end === null ? "now" : utcDay(end) === utcDay(facts.start) ? utcClock(end) : utcDayClock(end);
    parts.push(
      `ran ${utcDayClock(facts.start)} to ${to} (${agoWords((end ?? now) - facts.start)})`
    );
  }
  const time = detail.time_by_part;
  if (time === null) {
    parts.push("no agent data");
  } else {
    const split = workSplit(time);
    parts.push(
      <>
        {before ? `${utcDay(windowStart)} to ${end === null ? "now" : utcDayClock(end)}: ` : ""}
        <b>{hoursFigure(split.work)} h</b> work, {hoursFigure(split.waiting)} h waiting
      </>
    );
  }
  if (detail.spans_unknown === null) {
    parts.push(
      detail.compactions.length === 0 ? (
        "no compaction"
      ) : (
        <b>{pluralWords(detail.compactions.length, "compaction")}</b>
      )
    );
  }
  if (detail.subagents.length > 0) {
    const compactions = detail.subagents.reduce((total, one) => total + one.compactions.length, 0);
    parts.push(
      <>
        <b>{figureWords(detail.subagents.length)}</b>{" "}
        {detail.subagents.length === 1 ? "subagent" : "subagents"}
        {compactions > 0 ? `, ${pluralWords(compactions, "compaction")}` : ""}
      </>
    );
  }
  const usd = dollarWords(detail.cost?.usd_recorded ?? 0);
  if (usd !== null) {
    parts.push(
      <>
        at least <b>{usd}</b>
      </>
    );
  }
  const top = Object.entries(time?.by_tool ?? {}).sort((a, b) => b[1].ms - a[1].ms)[0];
  if (top !== undefined && top[1].ms > 0) {
    parts.push(
      <>
        most time in <b>{top[0]}</b> ({spanWords(top[1].ms)})
      </>
    );
  }
  return parts;
}

function sessionState(facts: SessionFacts, now: number, noStep: string): ChartState {
  if (facts.open || facts.unknown) {
    if (facts.last === null) {
      return facts.open
        ? { text: `open · ${noStep}`, tone: "still" }
        : { text: noStep, tone: "muted" };
    }
    if (facts.atWork) return { text: `last step ${agoWords(now - facts.last)} ago`, tone: "work" };
    return facts.open
      ? { text: `open · last step ${agoWords(now - facts.last)} ago`, tone: "still" }
      : {
          text: `last step ${agoWords(now - facts.last)} ago · no record of its end`,
          tone: "plain",
        };
  }
  const text = [
    facts.stop === null ? "stopped" : `stopped ${agoWords(now - facts.stop)} ago`,
    facts.last === null ? noStep : `last step ${whenWords(facts.last, now)}`,
  ].join(" · ");
  return facts.failed ? { lead: "failed", text, tone: "bad" } : { text, tone: "plain" };
}

function readsOf(reads: readonly UseQueryResult<readonly DispatchEvent[]>[]) {
  return {
    events: reads.flatMap((read) => read.data ?? []),
    failed: reads.find((read) => read.isError) ?? null,
    pending: reads.some((read) => read.isPending),
  };
}

function markEventId(mark: TimelineMark): number | null {
  const id = MARK_EVENT.exec(mark.id)?.[1];
  return id === undefined ? null : Number(id);
}

function markIssue(mark: TimelineMark): string | null {
  const key = mark.href?.startsWith(DISPATCH_LINK) ? mark.href.slice(DISPATCH_LINK.length) : "";
  return key.split("/")[0] || null;
}

function issueEventOf(
  mark: TimelineMark,
  byId: ReadonlyMap<number, DispatchEvent>
): DispatchEvent | undefined {
  const id = markEventId(mark);
  return id === null ? undefined : byId.get(id);
}

function unreadMarks(
  marks: readonly TimelineMark[],
  byId: ReadonlyMap<number, DispatchEvent>
): [string, number[]][] {
  const byIssue = new Map<string, number[]>();
  for (const mark of marks) {
    const id = markEventId(mark);
    const key = markIssue(mark);
    if (!mark.truncated || id === null || key === null || byId.has(id)) continue;
    byIssue.set(key, [...(byIssue.get(key) ?? []), id]);
  }
  return [...byIssue].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
}

function markText(
  mark: TimelineMark,
  byId: ReadonlyMap<number, DispatchEvent>,
  issueKey: string
): LogWords | null {
  const event = mark.truncated ? issueEventOf(mark, byId) : undefined;
  if (event !== undefined) {
    const full = dispatchEventWords(event, issueKey);
    if (full !== null) return full;
  }
  const words = markWords(mark);
  if (words === null || !mark.truncated) return words;
  return { ...words, text: `${words.text}…` };
}

function sessionRows(
  detail: SessionDetail,
  facts: SessionFacts,
  wordsOf: (mark: TimelineMark) => LogWords | null
): ChartRow[] {
  const now = Date.parse(detail.observed_at);
  const rows: ChartRow[] = [
    {
      compactions: compactionTimes(detail.compactions),
      hours: detail.time_by_part === null ? null : hoursFigure(workSplit(detail.time_by_part).work),
      id: detail.session_id,
      kind: "agent",
      label: { compactions: detail.compactions.length, strong: true, text: facts.name },
      open: facts.start === null ? null : { from: facts.start, to: facts.open ? null : facts.end },
      size: "big",
      stages: resultDots(facts.results),
      state: sessionState(facts, now, noStepWords(detail)),
      stop: facts.stop === null ? null : { at: facts.stop, failed: facts.failed },
      work: workBuckets(detail.activity, detail.bucket_ms),
    },
  ];
  if (detail.subagents.length > 0) {
    const counts = subagentCounts(detail.subagents, detail.bucket_ms);
    const time = sumTimes(detail.subagents.map((one) => one.time_by_part));
    rows.push({
      cap: Math.max(1, ...counts.map((bucket) => bucket.count)),
      counts,
      hours: time === null ? null : hoursFigure(workSplit(time).work),
      id: `${detail.session_id}-subagents`,
      kind: "subagents",
      label: {
        compactions: detail.subagents.reduce((total, one) => total + one.compactions.length, 0),
        text: `${figureWords(detail.subagents.length)} ${detail.subagents.length === 1 ? "subagent" : "subagents"}`,
      },
      size: "kid",
      state: subagentState(counts, now),
    });
  }
  const marks: ChartMark[] = [
    ...detail.events.flatMap((mark): ChartMark[] => {
      const words = wordsOf(mark);
      return words === null
        ? []
        : [
            {
              at: Date.parse(mark.at),
              kind: "event",
              title: `${utcDayClock(mark.at)} ${words.text.slice(0, 120)}`,
            },
          ];
    }),
    ...facts.results
      .filter((one) => !one.passed)
      .map((one) => ({
        at: one.at,
        kind: "failres" as const,
        title: `${utcDayClock(one.at)} result: ${one.check} fail`,
      })),
  ];
  rows.push({
    id: "its-events",
    kind: "marks",
    label: { text: "its events" },
    marks,
    state: { text: pluralWords(marks.length, "event"), tone: "plain" },
  });
  return rows;
}

function SessionTime({
  detail,
  facts,
}: {
  readonly detail: SessionDetail;
  readonly facts: SessionFacts;
}): ReactNode {
  const time = detail.time_by_part;
  const subagentTime = sumTimes(detail.subagents.map((one) => one.time_by_part));
  const own = {
    cost: detail.cost?.usd_recorded ?? null,
    id: "all",
    label: { strong: true, text: "all" },
    time,
  };
  const ownMax = Math.max(
    rowsMax([own]),
    ...Object.values(time?.by_tool ?? {}).map((tool) => tool.ms)
  );
  const hasOwn = time !== null && workSplit(time).work + workSplit(time).waiting > 0;
  const hasSubagents =
    subagentTime !== null && workSplit(subagentTime).work + workSplit(subagentTime).waiting > 0;
  if (!hasOwn && !hasSubagents) return null;
  const now = Date.parse(detail.observed_at);
  const windowStart = Date.parse(detail.window.from);
  const from = Math.max(windowStart, facts.start ?? windowStart);
  const to = facts.end;
  const range =
    (facts.start ?? now) < windowStart
      ? `${utcDay(from)} to ${to === null ? "now" : utcDay(to)}`
      : `${utcDayClock(from)} to ${to === null ? "now" : utcDay(to) === utcDay(from) ? utcClock(to) : utcDayClock(to)}`;
  const subagentRow = {
    cost: null,
    id: "subagents",
    label: { text: "subagents" },
    time: subagentTime,
  };
  return (
    <DetailCard sub={`${range} · hours`} title="Where the time went">
      {hasOwn ? (
        <>
          <TimeRows max={ownMax} rows={[{ ...own, time }]} />
          <ToolRows max={ownMax} tools={time?.by_tool ?? {}} />
        </>
      ) : null}
      {hasSubagents ? (
        <>
          <h3 className="m-0 border-t border-line px-3 pb-2 pt-3 text-sm font-semibold">
            Its subagents
            <span className="ml-2 text-xs font-normal text-ink-muted">
              {figureWords(detail.subagents.length)}
            </span>
          </h3>
          <TimeRows max={rowsMax([subagentRow])} rows={[subagentRow]} />
        </>
      ) : null}
      <TimeLegend />
    </DetailCard>
  );
}

function resultEntries(found: readonly CheckResult[], name: string): LogEntry[] {
  return found.map((one) => ({
    at: new Date(one.at).toISOString(),
    author: name,
    id: `result-${one.at}-${one.check}`,
    kind: "result.recorded",
    person: false,
    who: { label: name },
    words: {
      text: `result: ${one.check} ${one.passed ? "pass" : "fail"}`,
      tone: one.passed ? "done" : "bad",
    },
  }));
}

function sessionEntries(
  detail: SessionDetail,
  name: string,
  found: readonly CheckResult[],
  wordsOf: (mark: TimelineMark) => LogWords | null
): LogEntry[] {
  const from = Date.parse(detail.window.from);
  const marks = detail.events.flatMap((mark): LogEntry[] => {
    const words = wordsOf(mark);
    return words === null
      ? []
      : [
          {
            at: mark.at,
            author: name,
            id: mark.id,
            kind: mark.kind,
            person: false,
            who: { label: name },
            words,
          },
        ];
  });
  return [
    ...marks,
    ...resultEntries(
      found.filter((one) => one.at >= from),
      name
    ),
  ].sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
}

function SessionBody({
  detail,
  issueKey,
  scope,
}: {
  readonly detail: SessionDetail;
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const resultKey = issueKey || detail.issues[0]?.key || "";
  const at = detail.observed_at;
  const recordKeys = [...new Set([issueKey, ...detail.issues.map((one) => one.key)])].filter(
    (key) => key !== ""
  );
  const records = useQueries({
    combine: readsOf,
    queries: recordKeys.map((key) => issueRecordQuery(key, at)),
  });
  const issueAgents = useQuery({
    ...issueSessionsQuery(resultKey, scope),
    enabled: resultKey !== "" && scope.project !== "",
  });
  const now = Date.parse(at);
  const windowStart = Date.parse(detail.window.from);
  const recorded = useMemo(
    () =>
      eventsUntil(
        [...records.events].sort(
          (a, b) => Date.parse(b.created_at) - Date.parse(a.created_at) || b.id - a.id
        ),
        now
      ),
    [now, records.events]
  );
  const recordedById = useMemo(
    () => new Map(recorded.map((event) => [event.id, event])),
    [recorded]
  );
  const unread = unreadMarks(detail.events, recordedById);
  const markReads = useQueries({
    combine: readsOf,
    queries: unread.map(([key, ids]) => markEventsQuery(key, ids, at)),
  });
  const byId = useMemo(() => {
    const found = new Map(recordedById);
    for (const event of markReads.events) found.set(event.id, event);
    return found;
  }, [recordedById, markReads.events]);
  const name =
    agentNames(issueAgents.data?.items ?? []).get(detail.session_id) ?? sessionName(detail);
  const facts = useMemo(() => sessionFacts(detail, recorded, name), [detail, name, recorded]);
  const wordsOf = useMemo(
    () => (mark: TimelineMark) => markText(mark, byId, resultKey),
    [byId, resultKey]
  );
  const issue = detail.issues.find((one) => one.key === issueKey) ?? detail.issues[0];
  const rows = useMemo(() => sessionRows(detail, facts, wordsOf), [detail, facts, wordsOf]);
  const counts = countParts(detail, facts);
  const failed = records.failed ?? markReads.failed;
  if (failed !== null) {
    return (
      <QueryError
        error={failed.error}
        message="Could not load the issue's events."
        onRetry={() => failed.refetch()}
        retrying={failed.isFetching}
      />
    );
  }
  if (records.pending || markReads.pending) {
    return <LoadingLine>Loading the events…</LoadingLine>;
  }
  return (
    <>
      <h1 className="m-0 mt-3 flex min-w-0 flex-wrap items-baseline gap-x-2 text-xl font-semibold">
        <span>{facts.name}</span>
        {issue === undefined ? null : (
          <span className="min-w-0 text-sm font-normal text-ink-secondary [overflow-wrap:anywhere]">
            on{" "}
            <Link
              className="font-mono no-underline hover:underline"
              to={activityIssueAddress(issue.key, { ...scope, project: projectOfKey(issue.key) })}
            >
              {issue.key}
            </Link>{" "}
            {issue.title}
          </span>
        )}
      </h1>
      <EndLine detail={detail} facts={facts} />
      <p
        className="m-0 mb-4 text-sm text-ink-secondary [&_b]:font-semibold [&_b]:text-ink-primary"
        data-testid="activity-session-counts"
      >
        {counts.map((part, index) => (
          <Fragment key={typeof part === "string" ? part : `part-${index}`}>
            {index === 0 ? null : " · "}
            {part}
          </Fragment>
        ))}
      </p>
      <ActivityChart
        label="This session over time, now on the left"
        rows={rows}
        window={{
          amber: facts.open && !facts.atWork,
          first: Math.max(windowStart, timeOf(detail.started_at) ?? windowStart),
          last: facts.end ?? facts.last ?? now,
          now,
        }}
      >
        {detail.spans_unknown === null
          ? undefined
          : `no agent data: ${detail.spans_unknown.detail}`}
      </ActivityChart>
      <SessionTime detail={detail} facts={facts} />
      <LongestCalls calls={detail.longest_tool_calls.map((call) => ({ call, who: facts.name }))} />
      <DetailCard sub="its events, newest first" title="What it did">
        <EventLog
          empty="No events in these days."
          entries={sessionEntries(detail, facts.name, facts.results, wordsOf)}
        />
      </DetailCard>
    </>
  );
}

export function ActivitySessionPage(): ReactNode {
  const { id = "" } = useParams();
  const scope = useDetailScope("");
  const issueKey = useDetailIssue();
  const read = useQuery(sessionActivityQuery(id, scope));
  useDocumentTitle("Session · Activity · Dispatch");
  const backKey = issueKey || read.data?.issues[0]?.key || "";
  return (
    <article aria-label="Session activity" className="min-w-0 pb-8" data-testid="activity-session">
      <div className="flex min-w-0 items-center gap-3">
        {backKey === "" ? null : (
          <Link
            className="whitespace-nowrap text-sm text-ink-secondary no-underline hover:underline"
            to={activityIssueAddress(backKey, { ...scope, project: projectOfKey(backKey) })}
          >
            ← {backKey}
          </Link>
        )}
        {read.data === undefined ? null : (
          <span className="ml-auto whitespace-nowrap text-xs text-ink-muted">
            Data to {utcDayClock(read.data.observed_at)} UTC
          </span>
        )}
      </div>
      {scope.project === "" ? (
        <p className="text-sm text-ink-muted">
          This address names no project. Open the session from its issue.
        </p>
      ) : read.isPending ? (
        <LoadingLine>Loading the session…</LoadingLine>
      ) : read.isError ? (
        <QueryError
          error={read.error}
          message="Could not load the session."
          onRetry={() => read.refetch()}
          retrying={read.fetchStatus !== "idle"}
        />
      ) : (
        <SessionBody detail={read.data} issueKey={issueKey} scope={scope} />
      )}
    </article>
  );
}
