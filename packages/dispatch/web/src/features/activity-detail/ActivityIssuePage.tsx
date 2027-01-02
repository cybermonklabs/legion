import type {
  IssuePullRequestV2,
  IssueSessions,
  StuckPull,
} from "@legion/contracts/dispatch-api-v2";
import { Button } from "@legion/design/ui";
import { type ReactNode, useEffect, useMemo } from "react";
import { Link, useParams } from "react-router-dom";
import { isReadRefusal } from "../../api/client";
import type { DispatchEvent } from "../../api/types";
import { focusableIn } from "../../components/focus-place";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { TruncatedText } from "../../components/TruncatedText";
import { useNextPageFocus } from "../../hooks/useNextPageFocus";
import { safeExternalHref } from "../../lib/external-href";
import { ActivityChart } from "../activity-strip/ActivityChart";
import { type DesignTone, TONE_TEXT } from "../activity-strip/design-tone";
import { agoWords, figureWords, utcDay, utcDayClock } from "../activity-strip/design-words";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import {
  anyTimeSplit,
  DetailCard,
  type LongCall,
  LongestCalls,
  rowsMax,
  TimeLegend,
  type TimeRowData,
  TimeRows,
} from "./DetailCards";
import {
  activityIssueAddress,
  activitySessionAddress,
  type DetailScope,
  projectOfKey,
  useDetailScope,
} from "./detail-address";
import { pageMoment } from "./detail-read";
import { EventLog } from "./EventLog";
import type { LogEntry } from "./event-log-model";
import { eventWho } from "./event-who";
import { dispatchEventWords } from "./event-words";
import { IssueHead, useIssueView } from "./IssueHead";
import { issueChartRows } from "./issue-chart";
import {
  type AgentFacts,
  chartSpan,
  knownSums,
  shownMs,
  subagentSums,
  sumTimes,
} from "./issue-facts";
import { waitsTone } from "./issue-waits";

const CHART_LABEL = "Agents on this issue over time, now on the left";

function IssueChart({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const { bounded, facts, inherited, names, now, rule, sessions, sessionsData } = useIssueView(
    issueKey,
    scope
  );
  const rows = useMemo(() => {
    if (sessionsData === undefined) return null;
    const span = chartSpan(facts, subagentSums(sessionsData), sessionsData, now);
    return {
      rows: issueChartRows({
        events: bounded,
        facts,
        first: span.first,
        issueKey,
        names,
        now,
        scope,
        sessions: sessionsData,
        words: (event) => dispatchEventWords(event, issueKey),
      }),
      span,
    };
  }, [bounded, facts, issueKey, names, now, scope, sessionsData]);
  if (sessions.isPending) return <LoadingLine>Loading the agents…</LoadingLine>;
  if (sessionsData === undefined || rows === null) {
    return (
      <QueryError
        error={sessions.error}
        message="Could not load the agents."
        onRetry={() => sessions.refetch()}
        retrying={sessions.fetchStatus !== "idle"}
      />
    );
  }
  const tone: DesignTone = rule === null ? "plain" : waitsTone(rule);
  const unknown = sessionsData.spans_unknown;
  return (
    <>
      {sessions.isError ? (
        <QueryError
          error={sessions.error}
          message="Could not refresh the agents."
          onRetry={() => sessions.refetch()}
          retryLabel="Retry refresh"
          retrying={sessions.fetchStatus !== "idle"}
        />
      ) : null}
      {inherited.pending || !inherited.unread ? null : inherited.failed === null ? (
        <p className="m-0 mb-2 text-xs text-ink-muted" data-testid="activity-issue-results-unread">
          Results recorded on a parent issue could not be read, so a failed check may not show.
        </p>
      ) : (
        <QueryError
          error={inherited.failed.error}
          message="Could not read the results recorded on a parent issue."
          onRetry={() => inherited.failed?.refetch()}
          retrying={inherited.failed.isFetching}
        />
      )}
      <ActivityChart
        label={CHART_LABEL}
        rows={rows.rows}
        window={{
          amber: tone === "still" || tone === "bad",
          first: rows.span.first,
          last: rows.span.last,
          now,
        }}
      >
        {unknown !== null
          ? `no agent data: ${unknown.detail}`
          : facts.length === 0 && rows.rows.length <= 1
            ? "no agent data in these days"
            : undefined}
      </ActivityChart>
    </>
  );
}

function roleGroups(facts: readonly AgentFacts[]): Map<string, AgentFacts[]> {
  const groups = new Map<string, AgentFacts[]>();
  for (const one of facts) {
    const role = one.name.replace(/ \d+$/, "");
    groups.set(role, [...(groups.get(role) ?? []), one]);
  }
  return groups;
}

function issueTimeRows(
  facts: readonly AgentFacts[],
  sessions: IssueSessions,
  scope: DetailScope,
  issueKey: string
): TimeRowData[] {
  const groups = [...roleGroups(facts)].map(([role, members]) => {
    const time = sumTimes(members.map((one) => one.agent.time_by_part));
    const subagents = knownSums(members.map((one) => one.agent.subagents)).filter(
      (sum) => sum.count > 0
    );
    return { members, role, subagents, time, weight: shownMs(time) };
  });
  groups.sort((a, b) => b.weight - a.weight);
  const rows: TimeRowData[] = [];
  const sessionScope = { ...scope, cut: sessions.observed_at };
  for (const group of groups) {
    const [only] = group.members;
    rows.push({
      cost: group.members.reduce((total, one) => total + (one.agent.cost?.usd_recorded ?? 0), 0),
      id: `role-${group.role}`,
      label:
        group.members.length === 1 && only !== undefined
          ? {
              text: only.name,
              title: only.agent.title ?? only.name,
              to: activitySessionAddress(only.agent.session_id, sessionScope, issueKey),
            }
          : { count: `${group.members.length} agents`, strong: true, text: group.role },
      time: group.time,
    });
    if (group.subagents.length > 0) {
      const count = group.subagents.reduce((total, sum) => total + sum.count, 0);
      rows.push({
        cost: null,
        id: `role-${group.role}-subagents`,
        kid: true,
        label: { text: `${figureWords(count)} ${count === 1 ? "subagent" : "subagents"}` },
        time: sumTimes(group.subagents.map((sum) => sum.time_by_part)),
      });
    }
  }
  const other = sessions.subagents_parent_unknown;
  if (other !== null && other.count > 0) {
    rows.push({
      cost: null,
      id: "subagents-parent-unknown",
      label: { count: figureWords(other.count), strong: true, text: "other subagents" },
      time: other.time_by_part,
    });
  }
  return rows;
}

function IssueTimeCard({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const { facts, now, sessionsData } = useIssueView(issueKey, scope);
  if (sessionsData === undefined) return null;
  if (sessionsData.spans_unknown !== null) return null;
  const rows = issueTimeRows(facts, sessionsData, scope, issueKey);
  if (!anyTimeSplit(rows)) return null;
  const span = chartSpan(facts, subagentSums(sessionsData), sessionsData, now);
  return (
    <DetailCard sub={`${utcDay(span.first)} to ${utcDay(now)} · hours`} title="Where the time went">
      <TimeRows max={rowsMax(rows)} rows={rows} />
      <TimeLegend />
    </DetailCard>
  );
}

function IssueLongestCalls({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const { facts } = useIssueView(issueKey, scope);
  const calls: LongCall[] = facts.flatMap((one) =>
    one.agent.longest_tool_calls.map((call) => ({ call, who: one.name }))
  );
  return <LongestCalls calls={calls} />;
}

interface PullView {
  readonly hold: {
    readonly text: string;
    readonly title?: string;
    readonly tone: DesignTone;
  } | null;
  readonly id: string;
  readonly number: number;
  readonly repo: string;
  readonly state: string;
  readonly title: string;
  readonly url: string;
}

const LIVE = new Set(["draft", "open"]);

const KNOWN_STATES = new Set(["closed", "draft", "merged", "open"]);

const WAIT_WORDS: Readonly<Record<string, string>> = { changes_requested: "changes" };

function checksHold(pull: IssuePullRequestV2, now: number): PullView["hold"] {
  const failing = [...pull.failed_checks].sort(
    (a, b) => (b.at === null ? 0 : Date.parse(b.at)) - (a.at === null ? 0 : Date.parse(a.at))
  );
  const [first, ...rest] = failing;
  if (first === undefined) return null;
  return {
    text: `check ${first.name} failed${rest.length > 0 ? ` (and ${figureWords(rest.length)} more)` : ""}${first.at === null ? "" : ` · ${agoWords(now - Date.parse(first.at))} ago`}`,
    title: failing.map((check) => check.name).join(", "),
    tone: "bad",
  };
}

function pullHold(
  pull: IssuePullRequestV2,
  held: StuckPull | undefined,
  holdsRead: boolean,
  now: number
): PullView["hold"] {
  const checks = checksHold(pull, now);
  if (checks !== null) return checks;
  if (!holdsRead) return { text: "no record", tone: "muted" };
  if (held === undefined) return null;
  const wait = held.line.waits_on;
  if (wait.kind === "none" || wait.kind === "check") return null;
  const since = wait.since === null ? null : Date.parse(wait.since);
  const actor = held.line.next_actor.label;
  return {
    text: `waits for ${WAIT_WORDS[wait.kind] ?? wait.kind}${actor === null ? "" : ` ${actor}`}${since === null ? "" : ` · ${agoWords(now - since)}`}`,
    title: wait.label,
    tone: "plain",
  };
}

const STATE_TONE: Readonly<Record<string, DesignTone>> = {
  closed: "muted",
  draft: "plain",
  merged: "done",
  open: "plain",
};

function PullRow({ pull }: { readonly pull: PullView }): ReactNode {
  const href = safeExternalHref(pull.url);
  const bad = pull.hold?.tone === "bad";
  const known = KNOWN_STATES.has(pull.state);
  return (
    <div
      className="grid items-baseline gap-x-3 border-t border-surface-muted px-3 py-1 text-sm grid-cols-[60px_minmax(0,1fr)] [grid-template-areas:'s_ti''h_h'] min-[720px]:grid-cols-[70px_minmax(0,1fr)_260px] min-[720px]:[grid-template-areas:'s_ti_h']"
      data-pull={pull.id}
    >
      <span
        className={`text-xs font-semibold [grid-area:s] ${TONE_TEXT[bad ? "bad" : known ? (STATE_TONE[pull.state] ?? "plain") : "muted"]}`}
      >
        {known ? pull.state : "no record"}
      </span>
      <span className="min-w-0 [grid-area:ti]">
        <TruncatedText className="block" title={`#${pull.number} ${pull.title}`}>
          {href === null ? (
            <span className="font-mono text-xs text-ink-secondary">#{pull.number}</span>
          ) : (
            <a
              className="font-mono text-xs text-ink-secondary no-underline hover:underline"
              href={href}
              rel="noreferrer"
              target="_blank"
            >
              #{pull.number}
            </a>
          )}{" "}
          {pull.title}
        </TruncatedText>
      </span>
      <span
        className={`min-w-0 text-xs [grid-area:h] ${pull.hold === null ? "" : TONE_TEXT[pull.hold.tone]} ${bad ? "font-semibold" : ""} [overflow-wrap:anywhere]`}
        title={pull.hold?.title}
      >
        {pull.hold?.text ?? ""}
      </span>
    </div>
  );
}

function PullCard({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const { now, ownPulls, pullPages, pulls, pullsMixed, pullsWhole, stuck, stuckData } =
    useIssueView(issueKey, scope);
  const holdsRead = stuckData !== undefined || stuck.isPending;
  const {
    fetchNextPage,
    hasNextPage,
    isFetching,
    isFetchingNextPage,
    isFetchNextPageError,
    refetch,
  } = pulls;
  useEffect(() => {
    if (isFetching) return;
    if (pullsMixed) void refetch();
    else if (hasNextPage && !isFetchNextPageError) void fetchNextPage();
  }, [fetchNextPage, hasNextPage, isFetching, isFetchNextPageError, pullsMixed, refetch]);
  const views: PullView[] = (pullsMixed ? [] : pullPages)
    .flatMap((page) => page.items ?? [])
    .map((pull) => {
      const id = `${pull.repo}#${pull.number}`;
      const held = ownPulls.get(id);
      const live = pull.state === "open";
      return {
        hold: live ? pullHold(pull, held, holdsRead, now) : null,
        id,
        number: pull.number,
        repo: pull.repo,
        state: live && pull.draft === true ? "draft" : pull.state,
        title: held?.title ?? pull.repo,
        url: held?.url ?? `https://github.com/${pull.repo}/pull/${pull.number}`,
      };
    })
    .sort((a, b) => Number(LIVE.has(b.state)) - Number(LIVE.has(a.state)) || b.number - a.number);
  const { onPagePress, pageControlRef, section } = useNextPageFocus({
    hasMore: hasNextPage,
    last: views.at(-1)?.id,
    rowAttribute: "data-pull",
    stopIn: (row) => focusableIn(row).at(-1),
  });
  if (scope.pinned) {
    return (
      <DetailCard title="Pull requests">
        <p className="m-0 px-3 pb-2 text-sm text-ink-secondary" data-testid="activity-pulls-pinned">
          Dispatch keeps no past record of pull requests.{" "}
          <Link to={activityIssueAddress(issueKey, { ...scope, cut: "", pinned: false })}>
            See them now
          </Link>
        </p>
      </DetailCard>
    );
  }
  if (pulls.isPending) return null;
  if (
    pulls.isError &&
    (isReadRefusal(pulls.error) || pulls.data === undefined || pulls.isRefetchError)
  ) {
    return (
      <DetailCard title="Pull requests">
        <div className="px-3 pb-2">
          <QueryError
            error={pulls.error}
            message="Could not load the pull requests."
            onRetry={() => pulls.refetch()}
            retrying={pulls.fetchStatus !== "idle"}
          />
        </div>
      </DetailCard>
    );
  }
  const partial = !pullsWhole && isFetchNextPageError && !pullsMixed;
  if (!pullsWhole && !partial) {
    return (
      <DetailCard title="Pull requests">
        <div className="px-3 pb-2">
          <LoadingLine>Loading the pull requests…</LoadingLine>
        </div>
      </DetailCard>
    );
  }
  const total = pullPages.at(-1)?.total ?? views.length;
  if (total === 0 && views.length === 0) return null;
  const count = (state: string) => views.filter((view) => view.state === state).length;
  const live = views.filter((view) => LIVE.has(view.state)).length;
  const noRecord = views.filter((view) => !KNOWN_STATES.has(view.state)).length;
  const sub = [
    partial ? `${figureWords(views.length)} of ${figureWords(total)} read` : null,
    count("merged") > 0 ? `${figureWords(count("merged"))} merged` : null,
    count("closed") > 0 ? `${figureWords(count("closed"))} closed` : null,
    live > 0 ? `${figureWords(live)} open` : null,
    noRecord > 0 ? `${figureWords(noRecord)} with no record` : null,
  ]
    .filter((part): part is string => part !== null)
    .join(" · ");
  const shown = Math.max(live + 5, 10);
  const rest = views.slice(shown);
  return (
    <DetailCard sub={sub} title="Pull requests">
      <div
        ref={(node) => {
          section.current = node;
        }}
      >
        {views.slice(0, shown).map((pull) => (
          <PullRow key={pull.id} pull={pull} />
        ))}
        {rest.length === 0 ? null : (
          <details className="group border-t border-line">
            <summary className="cursor-pointer list-none px-3 py-2 text-sm text-ink-secondary">
              <b className="font-semibold text-ink-primary">
                {figureWords(rest.length)} older pull requests
              </b>
            </summary>
            {rest.map((pull) => (
              <PullRow key={pull.id} pull={pull} />
            ))}
          </details>
        )}
        {partial ? (
          <p className="m-0 border-t border-line px-3 py-2 text-sm">
            {isFetchingNextPage ? null : (
              <span className={TONE_TEXT.bad}>Could not load the rest. </span>
            )}
            <Button
              onClick={(event) => {
                onPagePress(event.currentTarget);
                void fetchNextPage();
              }}
              pending={isFetchingNextPage}
              ref={pageControlRef}
              variant="link"
            >
              {isFetchingNextPage ? "Loading…" : "Try again"}
            </Button>
          </p>
        ) : null}
      </div>
    </DetailCard>
  );
}

export function issueLogEntries(
  events: readonly DispatchEvent[],
  issueKey: string,
  names: ReadonlyMap<string, string>,
  sessionScope: DetailScope
): LogEntry[] {
  const entries: LogEntry[] = [];
  for (const event of events) {
    const words = dispatchEventWords(event, issueKey);
    if (words === null) continue;
    const who = eventWho(event.actor, names);
    entries.push({
      at: event.created_at,
      author: who.session ?? who.label,
      id: String(event.id),
      kind: event.type,
      person: who.kind === "person",
      who: {
        label: who.label,
        ...(who.title === undefined ? {} : { title: who.title }),
        ...(who.kind === "agent" && who.session !== null && names.has(who.session)
          ? { to: activitySessionAddress(who.session, sessionScope, issueKey) }
          : {}),
      },
      words,
    });
  }
  return entries;
}

function IssueEventsCard({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const { names, ordered, record } = useIssueView(issueKey, scope);
  const entries = useMemo(
    () => issueLogEntries(ordered, issueKey, names, scope),
    [issueKey, names, ordered, scope]
  );
  return (
    <DetailCard sub="newest first" title="What happened">
      {record.isPending ? (
        <div className="px-3 pb-2">
          <LoadingLine>Loading the events…</LoadingLine>
        </div>
      ) : record.isError &&
        (record.data === undefined || (record.isRefetchError && isReadRefusal(record.error))) ? (
        <div className="px-3 pb-2">
          <QueryError
            error={record.error}
            message="Could not load the events."
            onRetry={() => record.refetch()}
            retrying={record.fetchStatus !== "idle"}
          />
        </div>
      ) : (
        <EventLog empty="No events in these days." entries={entries} />
      )}
    </DetailCard>
  );
}

function IssueBody({
  issueKey,
  scope,
}: {
  readonly issueKey: string;
  readonly scope: DetailScope;
}): ReactNode {
  const { empty, issue, refused } = useIssueView(issueKey, scope);
  if (refused !== null) {
    return (
      <QueryError
        error={refused.error}
        message="Could not load the issue."
        onRetry={() => refused.refetch()}
        retrying={refused.fetchStatus !== "idle"}
      />
    );
  }
  if (issue.data === undefined) return <IssueHead issueKey={issueKey} scope={scope} />;
  if (empty) {
    return (
      <>
        <IssueHead issueKey={issueKey} scope={scope} />
        <p className="text-sm text-ink-muted" data-testid="activity-issue-empty">
          No agent data: these days start after the page's time, {utcDayClock(pageMoment(scope))}{" "}
          UTC.
        </p>
        <IssueEventsCard issueKey={issueKey} scope={scope} />
      </>
    );
  }
  return (
    <>
      <IssueHead issueKey={issueKey} scope={scope} />
      <IssueChart issueKey={issueKey} scope={scope} />
      <IssueTimeCard issueKey={issueKey} scope={scope} />
      <IssueLongestCalls issueKey={issueKey} scope={scope} />
      <PullCard issueKey={issueKey} scope={scope} />
      <IssueEventsCard issueKey={issueKey} scope={scope} />
    </>
  );
}

export function ActivityIssuePage(): ReactNode {
  const { key = "" } = useParams();
  const scope = useDetailScope(projectOfKey(key));
  useDocumentTitle(`${key} · Activity · Dispatch`);
  return (
    <article aria-label="Issue activity" className="min-w-0 pb-8" data-testid="activity-issue">
      <IssueBody issueKey={key} scope={scope} />
    </article>
  );
}
