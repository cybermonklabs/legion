import {
  hashKey,
  type InfiniteData,
  type QueryKey,
  type UseInfiniteQueryResult,
  useInfiniteQuery,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { isNotOfferedYet } from "../../../api/client";
import { type PageRead, usePageRead, usePageReads } from "../../../api/page-error";
import { userStateQuery, whoAmIQuery } from "../../../api/queries";
import { owesRefresh } from "../../../api/query-refresh";
import type { IssueDetails, MyReplyRow } from "../../../api/types";
import { useErrorControl } from "../../../components/PageError";
import { QueryError } from "../../../components/QueryError";
import { errorOf } from "../../../components/read-button";
import { focusVisibleRing, pageLineBorder, pageMutedText } from "../../../theme/shell-classes";
import { threadQuery } from "../../dashboard/ThreadItem";
import { useAgentText } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { EVENT_FRESH, standsFailed } from "../../refs/reference-target";
import { issueUnreadRepliesQuery, waitingRows } from "../../threads/waiting-rows";
import { agentRoleWord } from "../agent-role";
import { pageChrome } from "../page-structure";
import { ANSWER_LINES, EMPTY_STATE_LINES, THREADS_WORDS } from "../page-words";
import { ShowNext } from "./ShowNext";
import { FIRST_CHOICE, type ThreadChoice, ThreadChoices } from "./ThreadChoices";
import { ThreadRow } from "./ThreadRow";
import { type MarkReads, recordMark } from "./thread-marks";
import { mergeThreads, recordsOf, type ThreadPage } from "./thread-merge";
import {
  askThreadsQuery,
  commentThreadsQuery,
  messageThreadsQuery,
  THREADS_PAGE,
  threadEventsQuery,
} from "./thread-reads";
import type { ThreadRecord, ThreadSource } from "./thread-records";
import { type RowNames, type RowText, threadRow } from "./thread-row";

export function useRowNames(
  project: string,
  records: readonly ThreadRecord[] | undefined
): RowNames {
  const source = JSON.stringify(
    records?.map((record) => [
      record.kind === "message" ? record.root.target : null,
      record.writes.map(({ author }) => [author.kind, author.id]),
    ]) ?? []
  );
  const text = useAgentText(project, source);
  return useMemo(
    () => ({
      author: (actor) =>
        actor.kind === "session" ? agentRoleWord(text.author(actor)) : text.author(actor),
      project,
    }),
    [project, text]
  );
}

export interface ChoiceView {
  readonly rows: readonly ThreadRecord[] | undefined;
  readonly left: number;
  readonly busy: boolean;
  readonly held: boolean;
  readonly failed: readonly PageRead[];
  readonly nextError?: unknown;
  readonly retryNext?: () => void;
  readonly olderBuild: boolean;
}

interface RouteRead {
  readonly id: string;
  readonly key: QueryKey;
  readonly pages: readonly ThreadPage[] | undefined;
  readonly read: PageRead;
  readonly refreshing: boolean;
  readonly hasNext: boolean;
  readonly nextFailed: boolean;
  readonly next: () => Promise<unknown>;
}

function useRouteRead<P extends ThreadPage>(
  id: string,
  key: QueryKey,
  query: UseInfiniteQueryResult<InfiniteData<P, unknown>, unknown>
): RouteRead {
  const client = useQueryClient();
  const read = keepFailedRead(usePageRead(key, query), query);
  const cached = client.getQueryCache().find({ exact: true, queryKey: key });
  const next = () => query.fetchNextPage({ cancelRefetch: false });
  return {
    hasNext: query.hasNextPage,
    id,
    key,
    next,
    nextFailed: query.isFetchNextPageError,
    pages: read.kind === "refused" ? undefined : query.data?.pages,
    read: {
      ...read,
      refetch:
        query.isFetchNextPageError && read.kind === "old"
          ? next
          : () => query.refetch({ cancelRefetch: false }),
    },
    refreshing: read.fetchStatus !== "idle" || (cached !== undefined && owesRefresh(client, cached)),
  };
}

function keepFailedRead(
  read: PageRead,
  query: Parameters<typeof standsFailed>[0] | undefined
): PageRead {
  if (read.kind !== "loading" || query === undefined || !standsFailed(query)) return read;
  return { ...read, error: read.ended.error, kind: "failed", replaced: true };
}

function failedReads(reads: readonly PageRead[]): readonly PageRead[] {
  return reads.filter((read) => read.kind === "old" || read.replaced);
}

function useMergedChoice({
  mine,
  on,
  routes,
  shown,
}: {
  readonly mine?: string;
  readonly on: boolean;
  readonly routes: readonly RouteRead[];
  readonly shown: number;
}): ChoiceView {
  const answered = routes.filter(
    (route) =>
      route.pages !== undefined ||
      route.read.kind === "loading" ||
      isNotOfferedYet(route.read.error)
  );
  const identity = hashKey(routes.map((route) => route.key));
  const lastDrawn = useRef<DrawnChoice | undefined>(undefined);
  const refused = routes.some((route) => route.read.kind === "refused");
  const before =
    !refused && lastDrawn.current?.identity === identity ? lastDrawn.current : undefined;
  const merged = mergeThreads({
    mine,
    routes: answered.map((route) => route.pages ?? []),
    shown: before?.whole === true && shown > THREADS_PAGE ? Number.POSITIVE_INFINITY : shown,
  });
  useEffect(() => {
    if (!on) return;
    for (const at of merged.refill) {
      const route = answered[at];
      if (route?.hasNext === true && route.read.kind === "current" && !route.refreshing) {
        void route.next();
      }
    }
  });
  const drawn = on && answered.length > 0 && answered.every((route) => route.pages !== undefined);
  const wanted = merged.refill.flatMap((at) => answered[at] ?? []);
  const waiting = wanted.length > 0;
  const blocked = wanted.some(
    (route) => route.read.kind === "old" && route.read.fetchStatus === "idle"
  );
  const refreshing = new Set(
    routes
      .filter((route) => route.refreshing || route.read.kind === "old")
      .map((route) => route.id)
  );
  const fresh: DrawnRows = {
    left: merged.left,
    routeOf: routeOfRecords(answered),
    rows: merged.rows,
  };
  const now: DrawnRows | undefined = !drawn
    ? undefined
    : waiting
      ? (before?.drawn ?? fresh)
      : keptThrough(fresh, before?.drawn, refreshing);
  useLayoutEffect(() => {
    if (refused) lastDrawn.current = undefined;
    if (now === undefined || waiting) return;
    const whole =
      refreshing.size === 0
        ? shown > THREADS_PAGE && merged.left === 0 && answered.length === routes.length
        : (before?.whole ?? false);
    lastDrawn.current = { drawn: now, identity, whole };
  });
  const left = now?.left ?? 0;
  const pageFailures = wanted.filter((route) => route.nextFailed && route.read.kind === "old");
  const retryNext = drawn && left > 0 && pageFailures.length > 0;
  return {
    busy: on && waiting && (!blocked || wanted.some((route) => route.refreshing)),
    failed: on
      ? failedReads(
          routes
            .filter((route) => !retryNext || !pageFailures.includes(route))
            .map((route) => route.read)
        ).filter((read) => !isNotOfferedYet(read.error))
      : [],
    held:
      drawn &&
      blocked &&
      (!retryNext || wanted.some((route) => !route.nextFailed && route.read.kind === "old")),
    left,
    nextError: errorOf(pageFailures.map((route) => route.read)),
    ...(retryNext
      ? {
          retryNext: () => {
            for (const route of pageFailures) void route.next();
          },
        }
      : {}),
    olderBuild: on && routes.some((route) => isNotOfferedYet(route.read.error)),
    rows: now?.rows,
  };
}

interface DrawnRows {
  readonly left: number;
  readonly rows: readonly ThreadRecord[];
  readonly routeOf: ReadonlyMap<string, string>;
}

interface DrawnChoice {
  readonly drawn: DrawnRows;
  readonly identity: string;
  readonly whole: boolean;
}

function routeOfRecords(routes: readonly RouteRead[]): ReadonlyMap<string, string> {
  const routeOf = new Map<string, string>();
  for (const route of routes) {
    for (const page of route.pages ?? []) {
      for (const source of page.threads ?? []) {
        for (const record of recordsOf(source)) {
          if (!routeOf.has(record.id)) routeOf.set(record.id, route.id);
        }
      }
    }
  }
  return routeOf;
}

function keptThrough(
  fresh: DrawnRows,
  before: DrawnRows | undefined,
  refreshing: ReadonlySet<string>
): DrawnRows {
  if (refreshing.size === 0 || before === undefined) return fresh;
  const present = new Set(fresh.rows.map((record) => record.id));
  const rows = [...fresh.rows];
  const routeOf = new Map(fresh.routeOf);
  let anchor: string | undefined;
  for (const record of before.rows) {
    if (present.has(record.id)) {
      anchor = record.id;
      continue;
    }
    const route = before.routeOf.get(record.id);
    if (route === undefined || !refreshing.has(route) || fresh.routeOf.has(record.id)) continue;
    const after = anchor;
    rows.splice(after === undefined ? 0 : rows.findIndex((one) => one.id === after) + 1, 0, record);
    routeOf.set(record.id, route);
    anchor = record.id;
  }
  return rows.length === fresh.rows.length ? fresh : { left: fresh.left, routeOf, rows };
}

function heldThreads(routes: readonly RouteRead[]): ReadonlyMap<string, readonly ThreadRecord[]> {
  const held = new Map<string, readonly ThreadRecord[]>();
  for (const route of routes) {
    for (const page of route.pages ?? []) {
      for (const source of page.threads ?? []) {
        const records = recordsOf(source);
        const thread = records[0]?.thread;
        if (thread !== undefined && !held.has(thread)) held.set(thread, records);
      }
    }
  }
  return held;
}

interface DrawnPages {
  readonly rows: readonly ThreadRecord[];
  readonly left: number;
}

function useWaitingChoice({
  held,
  heldSettled,
  issueKey,
  on,
  rows,
  shown,
}: {
  readonly held: ReadonlyMap<string, readonly ThreadRecord[]>;
  readonly heldSettled: boolean;
  readonly issueKey: string;
  readonly on: boolean;
  readonly rows: readonly MyReplyRow[] | undefined;
  readonly shown: number;
}): ChoiceView & { readonly read: readonly ThreadRecord[] } {
  const asked = (rows ?? []).slice(0, shown);
  const unheld = on ? asked.filter((row) => !held.has(row.thread_id)) : [];
  const queries = unheld.map((row) => {
    const { select: _texts, ...read } = threadQuery(issueKey, row);
    return { ...read, enabled: heldSettled };
  });
  const results = useQueries({ queries });
  const reads = usePageReads(
    queries.map((query) => query.queryKey),
    results
  ).map((read, at) => keepFailedRead(read, results[at]));
  const fetched = new Map<string, readonly ThreadRecord[]>();
  for (const [at, row] of unheld.entries()) {
    const data = results[at]?.data;
    const read = reads[at];
    if (data !== undefined && read?.replaced !== true) {
      fetched.set(row.thread_id, recordsOf(data as ThreadSource));
    } else if (read?.replaced === true) {
      fetched.set(row.thread_id, []);
    }
  }
  let ready = 0;
  while (ready < asked.length) {
    const page = asked.slice(ready, ready + THREADS_PAGE);
    if (page.some((row) => !held.has(row.thread_id) && !fetched.has(row.thread_id))) break;
    ready += page.length;
  }
  const drawn = on && rows !== undefined && (asked.length === 0 || ready > 0);
  const now: DrawnPages | undefined = drawn
    ? {
        left: (rows?.length ?? 0) - ready,
        rows: asked
          .slice(0, ready)
          .flatMap((row) => held.get(row.thread_id) ?? fetched.get(row.thread_id) ?? []),
      }
    : undefined;
  const lastWhole = useRef<{ readonly issueKey: string; readonly pages: DrawnPages } | undefined>(
    undefined
  );
  const whole = on && rows !== undefined && ready === asked.length;
  const refused = reads.some((read) => read.kind === "refused");
  useLayoutEffect(() => {
    if (refused || rows === undefined) lastWhole.current = undefined;
    else if (whole && now !== undefined) lastWhole.current = { issueKey, pages: now };
  });
  const before = lastWhole.current?.issueKey === issueKey ? lastWhole.current.pages : undefined;
  const pages = whole || !on || refused ? now : (before ?? now);
  return {
    busy: ready < asked.length,
    failed: failedReads(reads),
    held: false,
    left: pages?.left ?? 0,
    olderBuild: false,
    read: unheld.flatMap((row) => fetched.get(row.thread_id) ?? []),
    rows: pages?.rows,
  };
}

const FIRST_SHOWN: Readonly<Record<ThreadChoice, number>> = {
  agents: THREADS_PAGE,
  all: THREADS_PAGE,
  mine: THREADS_PAGE,
  waiting: THREADS_PAGE,
};

export interface ThreadLists {
  readonly choice: ThreadChoice;
  readonly choose: (next: ThreadChoice) => void;
  readonly view: ChoiceView;
  readonly showNext: () => void;
  readonly records: ReadonlyMap<string, ThreadRecord>;
  readonly marks: MarkReads | undefined;
  readonly settled: boolean;
  readonly reading: boolean;
}

export function useThreadLists(issue: IssueDetails): ThreadLists {
  const { key, project } = issue;
  const [choice, setChoice] = useState<ThreadChoice>(FIRST_CHOICE);
  const [opened, setOpened] = useState<ReadonlySet<ThreadChoice>>(() => new Set([FIRST_CHOICE]));
  const [shown, setShown] = useState(FIRST_SHOWN);

  const whoAmI = whoAmIQuery();
  const unread = issueUnreadRepliesQuery(key);
  const userState = userStateQuery();
  const eventPages = threadEventsQuery(key);
  const viewer = useQuery({ ...whoAmI, ...EVENT_FRESH });
  const replies = useQuery({ ...unread, ...EVENT_FRESH });
  const state = useQuery({ ...userState, ...EVENT_FRESH });
  const events = useInfiniteQuery({ ...eventPages, ...EVENT_FRESH });
  const markQueries = [viewer, replies, state, events];
  const markReads = usePageReads(
    [whoAmI.queryKey, unread.queryKey, userState.queryKey, eventPages.queryKey],
    markQueries
  ).map((read, at) => keepFailedRead(read, markQueries[at]));
  const login = markReads[0]?.kind === "refused" ? undefined : viewer.data?.login;

  const reads = {
    agents: messageThreadsQuery(key, "none"),
    asks: askThreadsQuery(key),
    comments: commentThreadsQuery(key),
    messages: messageThreadsQuery(key, "in"),
    mineAsks: askThreadsQuery(key, login),
    mineComments: commentThreadsQuery(key, login),
    mineMessages: messageThreadsQuery(key, "in", login),
  };
  const all = [
    useRouteRead("comments", reads.comments.queryKey, useInfiniteQuery(reads.comments)),
    useRouteRead("messages", reads.messages.queryKey, useInfiniteQuery(reads.messages)),
    useRouteRead("asks", reads.asks.queryKey, useInfiniteQuery(reads.asks)),
  ];
  const mineOn = opened.has("mine") && login !== undefined;
  const mine = [
    useRouteRead(
      "mine-comments",
      reads.mineComments.queryKey,
      useInfiniteQuery({ ...reads.mineComments, enabled: mineOn })
    ),
    useRouteRead(
      "mine-messages",
      reads.mineMessages.queryKey,
      useInfiniteQuery({ ...reads.mineMessages, enabled: mineOn })
    ),
    useRouteRead(
      "mine-asks",
      reads.mineAsks.queryKey,
      useInfiniteQuery({ ...reads.mineAsks, enabled: mineOn })
    ),
  ];
  const agentsOn = opened.has("agents");
  const agents = [
    useRouteRead(
      "agents",
      reads.agents.queryKey,
      useInfiniteQuery({ ...reads.agents, enabled: agentsOn })
    ),
  ];

  const allView = useMergedChoice({ on: true, routes: all, shown: shown.all });
  const mineView = useMergedChoice({
    mine: login,
    on: mineOn,
    routes: mine,
    shown: shown.mine,
  });
  const agentsView = useMergedChoice({ on: agentsOn, routes: agents, shown: shown.agents });
  const held = heldThreads(mineOn ? [...all, ...mine] : all);
  const settled = all.every((route) => route.read.kind !== "loading");
  const waitingView = useWaitingChoice({
    held,
    heldSettled: settled,
    issueKey: key,
    on: opened.has("waiting"),
    rows: waitingRows(markReads[1]?.kind === "refused" ? undefined : replies.data, project),
    shown: shown.waiting,
  });

  const marks: MarkReads | undefined =
    login === undefined ||
    replies.data === undefined ||
    state.data === undefined ||
    events.data === undefined ||
    markReads.some((read) => read.kind === "refused")
      ? undefined
      : {
          events: events.data,
          issueKey: key,
          issueOpen: issue.closed_at === null,
          reader: login,
          replies: replies.data,
          state: state.data,
        };

  const choose = useCallback((next: ThreadChoice) => {
    setChoice(next);
    setOpened((before) => (before.has(next) ? before : new Set([...before, next])));
  }, []);
  const showNext = useCallback(
    () => setShown((before) => ({ ...before, [choice]: before[choice] + THREADS_PAGE })),
    [choice]
  );

  const views: Readonly<Record<ThreadChoice, ChoiceView>> = {
    agents: agentsView,
    all: allView,
    mine: mineView,
    waiting: waitingView,
  };
  const on = views[choice];
  const records = new Map<string, ThreadRecord>();
  for (const record of [
    ...[...held.values()].flat(),
    ...waitingView.read,
    ...(agentsView.rows ?? []),
    ...(allView.rows ?? []),
    ...(mineView.rows ?? []),
    ...(waitingView.rows ?? []),
  ]) {
    if (!records.has(record.id)) records.set(record.id, record);
  }
  return {
    choice,
    choose,
    marks,
    records,
    reading:
      all.some((route) => route.refreshing) ||
      (mineOn && mine.some((route) => route.refreshing)) ||
      (agentsOn && agents.some((route) => route.refreshing)),
    settled,
    showNext,
    view: {
      ...on,
      failed: [...markReads.filter((read) => read.replaced), ...on.failed],
      rows: marks === undefined ? undefined : on.rows,
    },
  };
}

const EMPTY_LINES: Readonly<Record<ThreadChoice, string>> = {
  agents: EMPTY_STATE_LINES.threads_agents,
  all: EMPTY_STATE_LINES.threads,
  mine: EMPTY_STATE_LINES.threads_mine,
  waiting: EMPTY_STATE_LINES.threads_waiting,
};

const ListRow = memo(
  function ListRow({
    issueKey,
    mark,
    record,
    text,
  }: {
    readonly issueKey: string;
    readonly mark: string | undefined;
    readonly record: ThreadRecord;
    readonly text: RowText;
  }): ReactNode {
    return (
      <ThreadRow
        href={buildIssuePath({ key: issueKey, kind: "threads", record: record.id })}
        issueKey={issueKey}
        mark={mark}
        record={record}
        text={text}
      />
    );
  },
  (before, after) =>
    before.issueKey === after.issueKey &&
    before.mark === after.mark &&
    before.record === after.record &&
    sameRowText(before.text, after.text)
);

function sameRowText(one: RowText, two: RowText): boolean {
  return (
    one.kind === two.kind &&
    one.agent === two.agent &&
    one.activity === two.activity &&
    one.people.length === two.people.length &&
    one.people.every((name, at) => name === two.people[at])
  );
}

export function ThreadList({
  issue,
  lists,
  onNewThread,
}: {
  readonly issue: IssueDetails;
  readonly lists: ThreadLists;
  readonly onNewThread: () => void;
}): ReactNode {
  const { choice, choose, marks, showNext, view } = lists;
  const names = useRowNames(issue.project, view.rows);
  const retry = useErrorControl(view.failed);
  return (
    <div className="flex min-w-0 flex-col gap-3" data-thread-list="">
      <ThreadChoices choice={choice} onChoose={choose} />
      {view.failed.length > 0 ? (
        <div data-failed-read="" key={choice}>
          <QueryError
            error={errorOf(view.failed)}
            message={ANSWER_LINES.threads_unreadable}
            onRetry={() => {
              for (const read of view.failed) void read.refetch({ cancelRefetch: false });
            }}
            reads={view.failed}
            retryRef={retry}
          />
        </div>
      ) : null}
      {view.olderBuild ? (
        <p className={`text-sm ${pageMutedText}`} role="status" {...pageChrome}>
          {ANSWER_LINES.threads_older_build}
        </p>
      ) : null}
      {view.rows === undefined || marks === undefined ? null : view.rows.length === 0 ? (
        view.failed.length === 0 ? (
          <p
            className={`text-sm ${pageMutedText}`}
            {...{ elementtiming: "issue-panel-empty" }}
            {...pageChrome}
          >
            {EMPTY_LINES[choice]}
          </p>
        ) : null
      ) : (
        <ol className="min-w-0">
          {view.rows.map((record) => (
            <ListRow
              issueKey={issue.key}
              key={record.id}
              mark={recordMark(record, marks)}
              record={record}
              text={threadRow(record, names)}
            />
          ))}
        </ol>
      )}
      {view.retryNext === undefined ? null : (
        <p role="status">{THREADS_WORDS.threads_page_failed}</p>
      )}
      <ShowNext
        busy={view.busy}
        error={view.nextError}
        held={view.held}
        left={view.left}
        onShow={view.retryNext ?? showNext}
      />
      <button
        className={`self-start rounded-lg border px-3 py-1 text-sm font-medium ${focusVisibleRing} ${pageLineBorder} ${pageMutedText}`}
        onClick={onNewThread}
        type="button"
        {...pageChrome}
      >
        {THREADS_WORDS.new_thread}
      </button>
    </div>
  );
}
