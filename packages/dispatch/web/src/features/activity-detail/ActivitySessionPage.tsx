import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode, useMemo } from "react";
import { Link, useParams } from "react-router-dom";
import { issueEventsQuery } from "../../api/issue-events";
import type { DispatchEvent } from "../../api/types";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { ActivityChart } from "../activity-strip/ActivityChart";
import type { ChartMark, ChartRow, ChartState, StageDot } from "../activity-strip/chart-model";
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
import { sessionActivityQuery } from "./detail-read";
import { EventLog } from "./EventLog";
import type { LogEntry } from "./event-log-model";
import { markWords } from "./event-words";
import {
  AT_WORK_MS,
  compactionTimes,
  endedOf,
  noStepWords,
  subagentCounts,
  subagentState,
  sumTimes,
  workBuckets,
  workSplit,
} from "./issue-facts";

const RESULT_ROUND_MS = 15 * 60_000;

function sessionName(detail: SessionDetail): string {
  return detail.role === null && detail.agent_name !== ""
    ? detail.agent_name
    : roleName(detail.role);
}

function timeOf(at: string | null | undefined): number | null {
  if (at === null || at === undefined) return null;
  const parsed = Date.parse(at);
  return Number.isNaN(parsed) ? null : parsed;
}

interface Result {
  readonly at: number;
  readonly check: string;
  readonly passed: boolean;
}

function results(events: readonly DispatchEvent[], session: string): Result[] {
  return events
    .flatMap((event): Result[] => {
      if (event.type !== "result.recorded") return [];
      if (event.actor.kind !== "session" || event.actor.id !== session) return [];
      const verdict = event.payload.verdict;
      if (verdict === undefined) return [];
      const check = (event.payload.check_block_id ?? "").replace(/^b-/, "");
      return [
        { at: Date.parse(event.created_at), check: check || "check", passed: verdict === "pass" },
      ];
    })
    .sort((a, b) => b.at - a.at);
}

interface SessionFacts {
  readonly atWork: boolean;
  readonly end: number | null;
  readonly failed: boolean;
  readonly failedChecks: readonly string[];
  readonly last: number | null;
  readonly name: string;
  readonly open: boolean;
  readonly results: readonly Result[];
  readonly start: number | null;
}

function sessionFacts(detail: SessionDetail, events: readonly DispatchEvent[]): SessionFacts {
  const now = Date.parse(detail.observed_at);
  const last = timeOf(detail.last_step?.at);
  const ended = endedOf(detail);
  const atWork = last !== null && now - last < AT_WORK_MS;
  const open = ended === null && (detail.alive === true || (detail.alive === null && atWork));
  const found = results(events, detail.session_id);
  const newest = found[0];
  const round =
    newest === undefined ? [] : found.filter((one) => newest.at - one.at < RESULT_ROUND_MS);
  const failedChecks = [...new Set(round.filter((one) => !one.passed).map((one) => one.check))];
  return {
    atWork: open && atWork,
    end: ended === null ? (open ? null : last) : timeOf(ended.at),
    failed: failedChecks.length > 0,
    failedChecks,
    last,
    name: sessionName(detail),
    open,
    results: found,
    start: timeOf(detail.started_at) ?? timeOf(detail.claimed_at),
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
  const ended = endedOf(detail);
  let tone: DesignTone = "plain";
  let lead = "Stopped";
  const rest: string[] = [];
  if (detail.spans_unknown !== null) {
    rest.push("agent data not recorded");
  }
  if (facts.open) {
    tone = facts.atWork ? "work" : "still";
    lead = facts.atWork ? "At work" : "Open, quiet";
    if (facts.last === null) rest.push(noStepWords(detail));
    else if (facts.atWork)
      rest.push(`last step ${agoWords(Math.max(60_000, now - facts.last))} ago`);
    else rest.push(`last step ${utcDayClock(facts.last)} (${agoWords(now - facts.last)} ago)`);
  } else {
    tone = facts.failed ? "bad" : "plain";
    lead = facts.failed ? "Failed" : "Stopped";
    rest.push(
      facts.last === null ? noStepWords(detail) : `last step ${whenWords(facts.last, now)}`
    );
    if (ended !== null) {
      const at = Date.parse(ended.at);
      const sameDay = facts.last !== null && utcDay(at) === utcDay(facts.last);
      rest.push(
        `session ended ${sameDay ? utcClock(at) : whenWords(at, now)} (${agoWords(now - at)} ago)`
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
      {rest.map((part) => (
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
    parts.push(`open since ${utcDay(claimed ?? facts.start ?? windowStart)}`);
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
        {before ? `${utcDay(windowStart)} to now: ` : ""}
        <b>{hoursFigure(split.work)} h</b> work, {hoursFigure(split.waiting)} h waiting
      </>
    );
  }
  parts.push(
    detail.compactions.length === 0 ? (
      "no compaction"
    ) : (
      <b>{pluralWords(detail.compactions.length, "compaction")}</b>
    )
  );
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
  const usd = detail.cost?.usd_recorded ?? 0;
  if (usd > 0) {
    parts.push(
      <>
        at least <b>{dollarWords(usd)}</b>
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
  if (facts.open) {
    if (facts.last === null) return { text: `open · ${noStep}`, tone: "still" };
    return facts.atWork
      ? { text: `last step ${agoWords(now - facts.last)} ago`, tone: "work" }
      : { text: `open · last step ${agoWords(now - facts.last)} ago`, tone: "still" };
  }
  const stopped = facts.end ?? facts.last;
  const text = [
    stopped === null ? "stopped" : `stopped ${agoWords(now - stopped)} ago`,
    facts.last === null ? noStep : `last step ${whenWords(facts.last, now)}`,
  ].join(" · ");
  return facts.failed ? { lead: "failed", text, tone: "bad" } : { text, tone: "plain" };
}

function eventMark(mark: TimelineMark, text: string): ChartMark {
  return {
    at: Date.parse(mark.at),
    kind: "event",
    title: `${utcDayClock(mark.at)} ${text.slice(0, 120)}`,
  };
}

function sessionRows(detail: SessionDetail, facts: SessionFacts): ChartRow[] {
  const now = Date.parse(detail.observed_at);
  const ended = endedOf(detail);
  const stages: StageDot[] = facts.results.map((one) => ({
    at: one.at,
    passed: one.passed,
    title: `${one.check} ${one.passed ? "passed" : "failed"} ${utcDayClock(one.at)}`,
  }));
  const rows: ChartRow[] = [
    {
      compactions: compactionTimes(detail.compactions),
      hours: detail.time_by_part === null ? null : hoursFigure(workSplit(detail.time_by_part).work),
      id: detail.session_id,
      kind: "agent",
      label: { compactions: detail.compactions.length, strong: true, text: facts.name },
      open: facts.start === null ? null : { from: facts.start, to: facts.open ? null : facts.end },
      size: "big",
      stages,
      state: sessionState(facts, now, noStepWords(detail)),
      stop: ended === null ? null : { at: Date.parse(ended.at), failed: facts.failed },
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
    ...detail.events.flatMap((mark) => {
      const words = markWords(mark);
      return words === null ? [] : [eventMark(mark, words.text)];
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

function resultEntries(found: readonly Result[], name: string): LogEntry[] {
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

function sessionEntries(detail: SessionDetail, name: string, found: readonly Result[]): LogEntry[] {
  const from = Date.parse(detail.window.from);
  const marks = detail.events.flatMap((mark): LogEntry[] => {
    const words = markWords(mark);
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
  const issueEvents = useInfiniteQuery({
    ...issueEventsQuery(resultKey),
    enabled: resultKey !== "",
  });
  const events = useMemo(() => issueEvents.data?.pages.flat() ?? [], [issueEvents.data]);
  const facts = useMemo(() => sessionFacts(detail, events), [detail, events]);
  const now = Date.parse(detail.observed_at);
  const issue = detail.issues.find((one) => one.key === issueKey) ?? detail.issues[0];
  const rows = useMemo(() => sessionRows(detail, facts), [detail, facts]);
  const windowStart = Date.parse(detail.window.from);
  const counts = countParts(detail, facts);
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
          amber: facts.open,
          first: Math.max(windowStart, facts.start ?? windowStart),
          last: facts.end ?? now,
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
          entries={sessionEntries(detail, facts.name, facts.results)}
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
