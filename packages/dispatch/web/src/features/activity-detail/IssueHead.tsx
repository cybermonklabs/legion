import type { IssueReadV2, IssueSessions } from "@legion/contracts/dispatch-api-v2";
import { useInfiniteQuery, useQueries, useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode, useMemo } from "react";
import { Link } from "react-router-dom";
import { isReadRefusal } from "../../api/client";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { TruncatedText } from "../../components/TruncatedText";
import { statusText } from "../../lib/issue-status";
import { type DesignTone, TONE_TEXT, WORK_LINK } from "../activity-strip/design-tone";
import {
  agoWords,
  dollarWords,
  figureWords,
  pluralWords,
  utcClock,
  utcDayClock,
  whenWords,
} from "../activity-strip/design-words";
import {
  activityIssueAddress,
  activitySessionAddress,
  type DetailScope,
  projectOfKey,
} from "./detail-address";
import {
  accessRefusal,
  emptyWindow,
  issueAtQuery,
  issueMoment,
  issuePullsQuery,
  issueRecordQuery,
  issueSessionsQuery,
  issueStuckQuery,
  pageMoment,
  readableData,
} from "./detail-read";
import { dispatchEventWords } from "./event-words";
import {
  type AgentFacts,
  agentFacts,
  agentNames,
  eventsUntil,
  lastSubagentStep,
  newestEventAt,
  newestFirst,
  subagentSums,
} from "./issue-facts";
import {
  type Blocker,
  type FailedCheck,
  failedChecks,
  headRule,
  issuePulls,
  pullChecks,
  type WaitsRule,
  waitsTone,
} from "./issue-waits";
import { useAncestorRecords } from "./result-records";

const QUOTE_CHARS = 140;

const BOLD: Readonly<Record<DesignTone, string>> = {
  bad: "[&_b]:text-danger",
  done: "[&_b]:text-success",
  muted: "[&_b]:text-ink-muted",
  plain: "[&_b]:text-ink-secondary",
  still: "[&_b]:text-attention-text",
  work: "[&_b]:text-link",
};

function plainQuote(text: string): string {
  const flat = text
    .replace(/\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\*\*|__|`/g, "")
    .replace(/\s+/g, " ")
    .trim();
  return flat.length > QUOTE_CHARS ? `${flat.slice(0, QUOTE_CHARS - 1)}…` : flat;
}

function AgentLinks({
  issueKey,
  scope,
  working,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
  readonly working: readonly AgentFacts[];
}): ReactNode {
  return working.map((one, index) => (
    <Fragment key={one.agent.session_id}>
      {index === 0 ? null : ", "}
      <Link
        className={WORK_LINK}
        title={one.agent.title ?? undefined}
        to={activitySessionAddress(one.agent.session_id, scope, issueKey)}
      >
        {one.name}
      </Link>
    </Fragment>
  ));
}

const OTHER_PULLS_SHOWN = 2;

function ChecksWords({
  checks,
  now,
  partial,
}: {
  readonly checks: readonly FailedCheck[];
  readonly now: number;
  readonly partial: boolean;
}): ReactNode {
  const [first, ...rest] = checks;
  const repos = new Set(checks.map((one) => one.repo)).size;
  const pullName = (one: FailedCheck) =>
    repos > 1 ? `${one.repo}#${one.number}` : `#${one.number}`;
  const others = [...new Set(rest.map(pullName))].filter(
    (name) => first === undefined || name !== pullName(first)
  );
  const shown = others.slice(0, OTHER_PULLS_SHOWN);
  const more = others.length - shown.length;
  return (
    <>
      {first === undefined ? null : (
        <span
          className={TONE_TEXT.bad}
          data-testid="activity-issue-checks"
          title={more > 0 ? [pullName(first), ...others].join(", ") : undefined}
        >
          {" · "}check {first.label} failed on {pullName(first)}
          {first.since === null ? "" : ` ${agoWords(now - first.since)} ago`}
          {shown.length === 0
            ? ""
            : ` (and on ${shown.join(", ")}${more > 0 ? ` and ${figureWords(more)} more` : ""})`}
        </span>
      )}
      {partial ? <span className="text-ink-muted"> · not all checks could be read</span> : null}
    </>
  );
}

function RuleWords({
  issueKey,
  now,
  rule,
  scope,
}: {
  readonly issueKey: string;
  readonly now: number;
  readonly rule: WaitsRule;
  readonly scope: DetailScope;
}): ReactNode {
  const since = (at: number) => `${utcDayClock(at)} (${agoWords(now - at)})`;
  switch (rule.kind) {
    case "done":
      return (
        <>
          <b>Done</b>
          {rule.closedAt === null
            ? ""
            : ` · closed ${utcDayClock(rule.closedAt)} (${agoWords(now - rule.closedAt)} ago)`}
        </>
      );
    case "ask": {
      const [ask] = rule.asks;
      if (ask === undefined) return null;
      const who = (ask.asked_of ?? ask.waiting_on_person ?? "a person").split("@")[0];
      const asked = Date.parse(ask.created_at);
      return (
        <>
          <b>Waits for {who} to answer</b>
          {rule.asks.length > 1 ? ` (${rule.asks.length} questions)` : ""} · since {since(asked)}: “
          {plainQuote(ask.question ?? "")}”
        </>
      );
    }
    case "blocker": {
      const [blocker, ...more] = rule.blockers;
      if (blocker === undefined) return null;
      if (blocker.key === null) return <b>Waits for an issue you cannot see</b>;
      return (
        <>
          <b>
            Waits for{" "}
            <Link
              className="font-mono"
              to={activityIssueAddress(blocker.key, {
                ...scope,
                project: projectOfKey(blocker.key),
              })}
            >
              {blocker.key}
            </Link>
          </b>{" "}
          {blocker.status === null ? "" : `(${statusText(blocker.status).toLowerCase()}) `}
          {blocker.title ?? ""}
          {more.length > 0 ? ` +${more.length}` : ""}
        </>
      );
    }
    case "comment":
      return (
        <>
          <b>Waits for an agent to act on {rule.by.label}’s comment</b> of {utcClock(rule.at)} (
          {agoWords(now - rule.at)} ago)
          {rule.working.length > 0 ? (
            <>
              {" · "}
              <AgentLinks issueKey={issueKey} scope={scope} working={rule.working} /> at work now
            </>
          ) : rule.subagents ? (
            " · subagents at work now"
          ) : (
            " · no agent at work"
          )}
        </>
      );
    case "working":
      return (
        <>
          <b>Agents work on it:</b>{" "}
          {rule.working.length > 0 ? (
            <AgentLinks issueKey={issueKey} scope={scope} working={rule.working} />
          ) : (
            "subagents"
          )}
          {" · "}last step {agoWords(Math.max(60_000, now - rule.last))} ago
        </>
      );
    case "review":
      return (
        <>
          <b>Waits for {rule.status === "testing" ? "testing" : "review"}</b>
          {rule.since === null ? "" : ` · since ${since(rule.since)}`}
        </>
      );
    case "stepless":
      return (
        <>
          <b>Waits for an agent</b> · no agent step since {since(rule.lastStep)}
          {rule.wrote === null
            ? ""
            : ` · ${rule.wrote.who.label} wrote ${whenWords(rule.wrote.at, now)}`}
          {rule.handed === null ? null : (
            <>
              {" · "}
              {rule.handed.how === "handed" ? "last handed to" : "last claimed by"}{" "}
              {rule.handed.facts === null ? (
                rule.handed.label
              ) : (
                <AgentLinks issueKey={issueKey} scope={scope} working={[rule.handed.facts]} />
              )}{" "}
              {utcDayClock(rule.handed.at)}
            </>
          )}
        </>
      );
    case "writing":
      return (
        <>
          <b>Agents write on it:</b>{" "}
          {rule.writers.map((who, index) => (
            <Fragment key={who.label}>
              {index === 0 ? null : ", "}
              {who.session === null ? (
                who.label
              ) : (
                <Link
                  className={WORK_LINK}
                  title={who.title}
                  to={activitySessionAddress(who.session, scope, issueKey)}
                >
                  {who.label}
                </Link>
              )}
            </Fragment>
          ))}{" "}
          · last {agoWords(Math.max(60_000, now - rule.at))} ago · no agent data
        </>
      );
    case "none":
      return (
        <>
          <b>Waits for an agent</b> · none in these days
          {rule.lastEvent === null ? "" : ` · last event ${utcDayClock(rule.lastEvent)}`}
        </>
      );
  }
}

function agentParts(
  facts: readonly AgentFacts[],
  sessions: IssueSessions | undefined
): ReactNode[] {
  const parts: ReactNode[] = [];
  const sums = sessions === undefined ? [] : subagentSums(sessions);
  const subagents = sums.reduce((total, sum) => total + sum.count, 0);
  if (
    sessions === undefined ||
    sessions.spans_unknown !== null ||
    (facts.length === 0 && subagents === 0)
  ) {
    parts.push("no agent data");
  } else {
    if (facts.length > 0) {
      const open = facts.filter((one) => one.open).length;
      const stopped = facts.filter((one) => !one.open && !one.unknown).length;
      parts.push(
        <>
          <b>{figureWords(facts.length)}</b> {facts.length === 1 ? "agent" : "agents"}
          {open > 0
            ? `, ${open} open`
            : stopped === facts.length
              ? facts.length === 1
                ? ", stopped"
                : ", all stopped"
              : ""}
        </>
      );
    }
    if (subagents > 0) {
      parts.push(
        <>
          <b>{figureWords(subagents)}</b> {subagents === 1 ? "subagent" : "subagents"}
        </>
      );
    }
    const compactions =
      facts.reduce((total, one) => total + one.agent.compactions.length, 0) +
      sums.reduce((total, sum) => total + sum.compactions, 0);
    if (compactions > 0) parts.push(pluralWords(compactions, "compaction"));
    const usd = dollarWords(
      facts.reduce((total, one) => total + (one.agent.cost?.usd_recorded ?? 0), 0)
    );
    if (usd !== null) {
      parts.push(
        <>
          at least <b>{usd}</b>
        </>
      );
    }
  }
  return parts;
}

function countsWords({
  agentsKnown,
  facts,
  issue,
  pulls,
  sessions,
}: {
  readonly agentsKnown: boolean;
  readonly facts: readonly AgentFacts[];
  readonly issue: Pick<IssueReadV2, "assignee" | "progress">;
  readonly pulls: { readonly open: number; readonly total: number } | null;
  readonly sessions: IssueSessions | undefined;
}): ReactNode[] {
  const parts: ReactNode[] = agentsKnown ? agentParts(facts, sessions) : [];
  const children = issue.progress?.children;
  if (children !== null && children !== undefined && children.total > 0) {
    parts.push(`${figureWords(children.done)} of ${figureWords(children.total)} child issues done`);
  }
  if (pulls !== null && pulls.total > 0) {
    parts.push(
      `${pluralWords(pulls.total, "pull request")}${pulls.open > 0 ? `, ${pulls.open} open` : ""}`
    );
  }
  if (issue.assignee !== null && issue.assignee !== "") {
    parts.push(`owner ${issue.assignee.split("@")[0]}`);
  }
  return parts;
}

export function useIssueView(issueKey: string, scope: DetailScope) {
  const moment = issueMoment(scope);
  const empty = emptyWindow(scope);
  const issue = useQuery(issueAtQuery(issueKey, moment));
  const parent = useQuery(issueAtQuery(issue.data?.parent ?? null, moment));
  const unmet = issue.data?.unmet_blockers ?? [];
  const blockerReads = useQueries({ queries: unmet.map((key) => issueAtQuery(key, moment)) });
  const record = useQuery(issueRecordQuery(issueKey, moment));
  const inherited = useAncestorRecords([issueKey], moment);
  const sessions = useQuery(issueSessionsQuery(issueKey, scope));
  const stuck = useQuery(issueStuckQuery(issueKey, scope));
  const pulls = useInfiniteQuery({ ...issuePullsQuery(issueKey), enabled: !scope.pinned });
  const stuckData = readableData(stuck);
  const sessionsData = readableData(sessions);
  const agentsKnown = empty || sessionsData !== undefined || !sessions.isPending;
  const ordered = useMemo(() => newestFirst(record.data ?? []), [record.data]);
  const now = Math.max(
    Date.parse(sessionsData?.observed_at ?? stuckData?.stuck?.as_of ?? pageMoment(scope)),
    newestEventAt(ordered),
    newestEventAt(inherited.events)
  );
  const bounded = useMemo(() => eventsUntil(ordered, now), [now, ordered]);
  const resultEvents = useMemo(
    () => [...bounded, ...eventsUntil(inherited.events, now)],
    [bounded, inherited.events, now]
  );
  const facts = useMemo(
    () => agentFacts(sessionsData?.items ?? [], resultEvents, now, issueKey),
    [issueKey, now, resultEvents, sessionsData]
  );
  const names = useMemo(() => agentNames(sessionsData?.items ?? []), [sessionsData]);
  const blockers: Blocker[] = unmet.map((key, index) => {
    const read = blockerReads[index];
    const held = read === undefined ? undefined : readableData(read);
    return held === undefined
      ? { key, status: null, title: null }
      : { key, status: held.status, title: held.title };
  });
  if (issue.data?.eligible === false && unmet.length === 0) {
    blockers.push({ key: null, status: null, title: null });
  }
  const sums = sessionsData === undefined ? [] : subagentSums(sessionsData);
  const subagentsLastStep = lastSubagentStep(sums);
  const rule =
    issue.data === undefined
      ? null
      : headRule({
          blockers,
          events: record.data === undefined ? null : bounded,
          facts: agentsKnown ? facts : null,
          issue: issue.data,
          names,
          now,
          subagentsLastStep,
          visible: (event) => dispatchEventWords(event, issueKey) !== null,
        });
  const pullData = scope.pinned ? undefined : readableData(pulls);
  const pullPages = pullData?.pages ?? [];
  const pullsMixed = pullPages.some((page) => page.revision !== pullPages[0]?.revision);
  const pullsWhole = pullData !== undefined && !pulls.hasNextPage && !pullsMixed;
  const ownPulls = issuePulls(stuckData?.items ?? [], issueKey);
  const checks = pullsWhole
    ? pullChecks(pullPages.flatMap((page) => page.items ?? []))
    : failedChecks(ownPulls.values());
  const checksPartial = !scope.pinned && !pullsWhole && !pulls.isPending && !pulls.isFetching;
  const refused = [issue, record].find((read) => accessRefusal(read.error));
  return {
    agentsKnown,
    bounded,
    checks,
    checksPartial,
    empty,
    facts,
    inherited,
    issue,
    names,
    now,
    ordered,
    ownPulls,
    parent,
    pullPages,
    pulls,
    pullsMixed,
    pullsWhole,
    record,
    refused: refused ?? null,
    rule,
    sessions,
    sessionsData,
    stuck,
    stuckData,
  };
}

export function IssueHead({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const {
    agentsKnown,
    checks,
    checksPartial,
    facts,
    issue,
    now,
    parent,
    pullPages,
    pullsWhole,
    record,
    rule,
    sessionsData,
  } = useIssueView(issueKey, scope);
  const parentKey = issue.data?.parent ?? null;
  if (issue.isError && (issue.data === undefined || isReadRefusal(issue.error))) {
    return (
      <QueryError
        error={issue.error}
        message="Could not load the issue."
        onRetry={() => issue.refetch()}
        retrying={issue.fetchStatus !== "idle"}
      />
    );
  }
  const details = issue.data;
  if (details === undefined) return <header className="min-h-16" />;
  const tone = rule === null ? "plain" : waitsTone(rule);
  const pullItems = pullPages.flatMap((page) => page.items ?? []);
  const pullCounts = pullsWhole
    ? {
        open: pullItems.filter((pull) => pull.state === "open" || pull.state === "draft").length,
        total: pullItems.length,
      }
    : null;
  const counts = countsWords({
    agentsKnown,
    facts,
    issue: details,
    pulls: pullCounts,
    sessions: sessionsData,
  });
  const parentTitle = readableData(parent)?.title;
  return (
    <header className="min-w-0" data-testid="activity-issue-head">
      <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
        <h1 className="m-0 flex min-w-0 flex-wrap items-baseline gap-x-2 text-xl font-semibold">
          <Link
            className="font-mono text-sm text-ink-secondary no-underline hover:underline"
            to={`/issues/${encodeURIComponent(issueKey)}`}
          >
            {issueKey}
          </Link>
          <span className="min-w-0 [overflow-wrap:anywhere]">{details.title}</span>
          <span
            className={`whitespace-nowrap text-sm font-semibold ${TONE_TEXT[details.status === "done" ? "done" : tone === "done" ? "plain" : tone]}`}
          >
            {details.status === "done" ? "done" : statusText(details.status).toLowerCase()}
          </span>
        </h1>
        <span className="ml-auto whitespace-nowrap text-xs text-ink-muted max-[719px]:ml-0 max-[719px]:basis-full">
          Data to {utcDayClock(now)} UTC
        </span>
      </div>
      {parentKey === null ? null : (
        <p className="m-0 mb-2 text-xs text-ink-muted">
          part of{" "}
          <Link
            className="font-mono no-underline hover:underline"
            to={activityIssueAddress(parentKey, { ...scope, project: projectOfKey(parentKey) })}
          >
            {parentKey}
          </Link>
          {parentTitle === undefined ? null : (
            <>
              {" "}
              <TruncatedText className="inline-block max-w-full align-bottom" title={parentTitle}>
                {parentTitle}
              </TruncatedText>
            </>
          )}
        </p>
      )}
      {rule !== null ? (
        <p
          className={`m-0 my-2 text-sm leading-prose [overflow-wrap:anywhere] [&_b]:font-semibold ${BOLD[tone]}`}
          data-testid="activity-issue-wait"
          data-wait-rule={rule.kind}
        >
          <RuleWords issueKey={issueKey} now={now} rule={rule} scope={scope} />
          <ChecksWords checks={checks} now={now} partial={checksPartial} />
        </p>
      ) : record.isError ? (
        <p className="m-0 my-2 text-sm text-ink-muted">Could not load the events.</p>
      ) : (
        <LoadingLine className="my-2">Loading the events…</LoadingLine>
      )}
      <p
        className="m-0 mb-4 text-sm text-ink-secondary [&_b]:font-semibold [&_b]:text-ink-primary"
        data-testid="activity-issue-counts"
      >
        {counts.map((part, index) => (
          <Fragment key={typeof part === "string" ? part : `part-${index}`}>
            {index === 0 ? null : " · "}
            {part}
          </Fragment>
        ))}
      </p>
    </header>
  );
}
