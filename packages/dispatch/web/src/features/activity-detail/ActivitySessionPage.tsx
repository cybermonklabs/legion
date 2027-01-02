import type { SessionDetail, TimelineMark } from "@legion/contracts/dispatch-api-v2";
import { useQueries, useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode, useMemo } from "react";
import { Link, useParams } from "react-router-dom";
import type { DispatchEvent } from "../../api/types";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { newestTimeFirst } from "../../lib/timestamps";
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
import { DetailCard, LongestCalls, rowsMax, TimeLegend, TimeRows, ToolRows } from "./DetailCards";
import {
  activityIssueAddress,
  type DetailScope,
  projectOfKey,
  useDetailIssue,
  useDetailScope,
} from "./detail-address";
import {
  accessRefusal,
  emptyWindow,
  issueAtQuery,
  issueMoment,
  issueRecordQuery,
  issueSessionsQuery,
  markEventsQuery,
  pageMoment,
  readableData,
  sessionActivityQuery,
} from "./detail-read";
import { EventLog } from "./EventLog";
import type { LogEntry, LogWords } from "./event-log-model";
import { dispatchEventWords, markWords } from "./event-words";
import {
  AT_WORK_MS,
  agentNames,
  bySession,
  type CheckResult,
  checkResults,
  compactionTimes,
  endedOf,
  eventsUntil,
  newestEventAt,
  newestFirst,
  noStepWords,
  resultDots,
  splitMs,
  subagentCounts,
  subagentState,
  sumTimes,
  timeOf,
  workBuckets,
  workSplit,
} from "./issue-facts";
import { type EventReads, eventReads, useAncestorRecords } from "./result-records";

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
  name: string,
  recording: ReadonlySet<string>,
  until: number
): SessionFacts {
  const now = Date.parse(detail.observed_at);
  const last = timeOf(detail.last_step?.at);
  const ended = endedOf(detail);
  const open = detail.alive === true;
  const unknown = detail.alive === null;
  const atWork = (open || unknown) && last !== null && now - last < AT_WORK_MS;
  const checks = checkResults(events, detail.session_id, until, recording);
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
  resultsUnread,
}: {
  readonly detail: SessionDetail;
  readonly facts: SessionFacts;
  readonly resultsUnread: boolean;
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
    else if (resultsUnread) rest.push("its results could not be read");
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
        {split.unknown > 0 ? `, ${hoursFigure(split.unknown)} h not known` : ""}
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
  entries: readonly LogEntry[]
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
    const counts = subagentCounts(
      detail.subagents,
      Date.parse(detail.window.from),
      detail.bucket_ms
    );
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
  const marks: ChartMark[] = entries.map((entry) => ({
    at: Date.parse(entry.at),
    kind: entry.kind === "result.recorded" && entry.words.tone === "bad" ? "failres" : "event",
    title: `${utcDayClock(entry.at)} ${entry.words.text.slice(0, 120)}`,
  }));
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
  const hasOwn = time !== null && splitMs(workSplit(time)) > 0;
  const hasSubagents = subagentTime !== null && splitMs(workSplit(subagentTime)) > 0;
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

function sessionEntries(input: {
  readonly detail: SessionDetail;
  readonly events: readonly DispatchEvent[];
  readonly issueKey: string;
  readonly name: string;
  readonly pinned: boolean;
  readonly recording: ReadonlySet<string>;
  readonly refused: ReadonlySet<string>;
  readonly until: number;
  readonly wordsOf: (mark: TimelineMark) => LogWords | null;
}): LogEntry[] {
  const { detail, events, name, recording, refused, until } = input;
  const from = Date.parse(detail.window.from);
  const to = input.pinned ? Date.parse(detail.window.to) : Number.POSITIVE_INFINITY;
  const fetched = new Set(events.map((event) => event.id));
  const withdrawn = new Set(
    events.flatMap((event) => (event.type === "result.retracted" ? [event.payload.result_id] : []))
  );
  const entry = (at: string, id: string, kind: string, words: LogWords): LogEntry => ({
    at,
    author: name,
    id,
    kind,
    person: false,
    who: { label: name },
    words,
  });
  const entries: LogEntry[] = [];
  for (const event of events) {
    const at = Date.parse(event.created_at);
    if (!bySession(event, detail.session_id) || at < from || at >= to || at > until) continue;
    const listed =
      event.type === "result.recorded"
        ? recording.has(event.payload.issue ?? event.issue_key ?? "") &&
          !withdrawn.has(event.payload.result_id)
        : recording.has(event.issue_key ?? "");
    const words = listed ? dispatchEventWords(event, input.issueKey) : null;
    if (words !== null)
      entries.push(entry(event.created_at, `dispatch-${event.id}`, event.type, words));
  }
  for (const mark of detail.events) {
    const id = markEventId(mark);
    if (id !== null && fetched.has(id)) continue;
    if (refused.has(markIssue(mark) ?? "")) continue;
    const words = input.wordsOf(mark);
    if (words !== null) entries.push(entry(mark.at, mark.id, mark.kind, words));
  }
  return entries.sort((a, b) => newestTimeFirst(a.at, b.at));
}

function SessionLog({
  entries,
  failed,
  pending,
  refused,
}: {
  readonly entries: readonly LogEntry[];
  readonly failed: EventReads["failed"];
  readonly pending: boolean;
  readonly refused: ReadonlySet<string>;
}): ReactNode {
  return (
    <DetailCard sub="its events, newest first" title="What it did">
      {pending ? (
        <div className="px-3 pb-2">
          <LoadingLine>Loading the events…</LoadingLine>
        </div>
      ) : (
        <>
          {refused.size === 0 ? null : (
            <p
              className="m-0 px-3 pb-2 text-xs text-ink-muted"
              data-testid="activity-session-refused"
            >
              You may not read the events of {[...refused].join(", ")}, so they are left out.
            </p>
          )}
          {failed === null ? null : (
            <div className="px-3 pb-2">
              <QueryError
                error={failed.error}
                message="Could not load the issue's events."
                onRetry={() => failed.refetch()}
                retrying={failed.isFetching}
              />
            </div>
          )}
          <EventLog empty="No events in these days." entries={entries} />
        </>
      )}
    </DetailCard>
  );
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
  const moment = issueMoment(scope);
  const listed = useMemo(() => detail.issues.map((one) => one.key), [detail.issues]);
  const issue = detail.issues.find((one) => one.key === issueKey) ?? detail.issues[0];
  const resultKey = issue?.key ?? "";
  const recordsOf = useMemo(() => eventReads(listed), [listed]);
  const records = useQueries({
    combine: recordsOf,
    queries: listed.map((key) => issueRecordQuery(key, moment)),
  });
  const inherited = useAncestorRecords(listed, moment);
  const heading = useQuery(issueAtQuery(issue?.key ?? null, moment));
  const agentsRead = issueSessionsQuery(resultKey, scope);
  const issueAgents = useQuery({ ...agentsRead, enabled: resultKey !== "" && agentsRead.enabled });
  const until = Math.max(
    Date.parse(detail.observed_at),
    newestEventAt(records.events),
    newestEventAt(inherited.events)
  );
  const recorded = useMemo(
    () => eventsUntil(newestFirst(records.events), until),
    [records.events, until]
  );
  const recordedById = useMemo(
    () => new Map(recorded.map((event) => [event.id, event])),
    [recorded]
  );
  const unread = unreadMarks(detail.events, recordedById);
  const markReads = useQueries({
    combine: eventReads(unread.map(([key]) => key)),
    queries: unread.map(([key, ids]) => markEventsQuery(key, ids, moment)),
  });
  const refused = useMemo(() => {
    const keys = new Set([...records.refused, ...markReads.refused]);
    if (issue !== undefined && accessRefusal(heading.error)) keys.add(issue.key);
    return keys;
  }, [heading.error, issue, markReads.refused, records.refused]);
  const byId = useMemo(() => {
    const found = new Map(recordedById);
    for (const event of markReads.events) found.set(event.id, event);
    return found;
  }, [recordedById, markReads.events]);
  const recording = useMemo(() => new Set(listed), [listed]);
  const events = useMemo(
    () => [...recorded, ...eventsUntil(inherited.events, until)],
    [inherited.events, recorded, until]
  );
  const name =
    agentNames(readableData(issueAgents)?.items ?? []).get(detail.session_id) ??
    sessionName(detail);
  const facts = useMemo(
    () => sessionFacts(detail, events, name, recording, until),
    [detail, events, name, recording, until]
  );
  const wordsOf = useMemo(
    () => (mark: TimelineMark) => markText(mark, byId, resultKey),
    [byId, resultKey]
  );
  const entries = useMemo(
    () =>
      sessionEntries({
        detail,
        events,
        issueKey: resultKey,
        name: facts.name,
        pinned: scope.pinned,
        recording,
        refused,
        until,
        wordsOf,
      }),
    [detail, events, facts.name, recording, refused, resultKey, scope.pinned, until, wordsOf]
  );
  const rows = useMemo(() => sessionRows(detail, facts, entries), [detail, entries, facts]);
  const counts = countParts(detail, facts);
  const title =
    issue === undefined
      ? null
      : (readableData(heading)?.title ??
        (scope.pinned || refused.has(issue.key) ? null : issue.title));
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
            </Link>
            {title === null ? null : ` ${title}`}
          </span>
        )}
      </h1>
      <EndLine detail={detail} facts={facts} resultsUnread={records.unread || inherited.unread} />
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
          first: Math.max(
            Date.parse(detail.window.from),
            timeOf(detail.started_at) ?? Date.parse(detail.window.from)
          ),
          last: facts.end ?? facts.last ?? Date.parse(detail.observed_at),
          now: Date.parse(detail.observed_at),
        }}
      >
        {detail.spans_unknown === null
          ? undefined
          : `no agent data: ${detail.spans_unknown.detail}`}
      </ActivityChart>
      <SessionTime detail={detail} facts={facts} />
      <LongestCalls calls={detail.longest_tool_calls.map((call) => ({ call, who: facts.name }))} />
      <SessionLog
        entries={entries}
        failed={records.failed ?? markReads.failed}
        pending={records.pending || markReads.pending}
        refused={refused}
      />
    </>
  );
}

function SessionRead({
  id,
  issueKey,
  scope,
}: {
  readonly id: string;
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const read = useQuery(sessionActivityQuery(id, scope));
  const detail = readableData(read);
  if (scope.project === "") {
    return (
      <p className="text-sm text-ink-muted">
        This address names no project. Open the session from its issue.
      </p>
    );
  }
  if (emptyWindow(scope)) {
    return (
      <p className="text-sm text-ink-muted">
        No data: these days start after the page's time, {utcDayClock(pageMoment(scope))} UTC.
      </p>
    );
  }
  if (read.isPending) return <LoadingLine>Loading the session…</LoadingLine>;
  if (detail === undefined) {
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
    <>
      {read.isError ? (
        <QueryError
          error={read.error}
          message="Could not refresh the session."
          onRetry={() => read.refetch()}
          retryLabel="Retry refresh"
          retrying={read.fetchStatus !== "idle"}
        />
      ) : null}
      <SessionBody detail={detail} issueKey={issueKey} scope={scope} />
    </>
  );
}

export function ActivitySessionPage(): ReactNode {
  const { id = "" } = useParams();
  const scope = useDetailScope("");
  const issueKey = useDetailIssue();
  const read = useQuery(sessionActivityQuery(id, scope));
  useDocumentTitle("Session · Activity · Dispatch");
  const detail = readableData(read);
  const issues = detail?.issues ?? [];
  const backKey = (issues.find((one) => one.key === issueKey) ?? issues[0])?.key ?? "";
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
        {detail === undefined ? null : (
          <span className="ml-auto whitespace-nowrap text-xs text-ink-muted">
            Data to {utcDayClock(detail.observed_at)} UTC
          </span>
        )}
      </div>
      <SessionRead id={id} issueKey={issueKey} scope={scope} />
    </article>
  );
}
