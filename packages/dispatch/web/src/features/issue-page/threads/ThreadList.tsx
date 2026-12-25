import {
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
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { useLocation, useNavigate } from "react-router-dom";
import { isNotOfferedYet } from "../../../api/client";
import { userStateQuery, whoAmIQuery } from "../../../api/queries";
import { owesRefresh } from "../../../api/query-refresh";
import type { IssueDetails, MyReplyRow } from "../../../api/types";
import { focusVisibleRing, pageLineBorder, pageMutedText } from "../../../theme/shell-classes";
import { threadQuery } from "../../dashboard/ThreadItem";
import { useAgentText } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { isPlainClick, opensInThisTab } from "../../refs/picture-lightbox";
import { EVENT_FRESH } from "../../refs/reference-target";
import { issueUnreadRepliesQuery, waitingRows } from "../../threads/waiting-rows";
import { agentRoleWord } from "../agent-role";
import { pageChrome } from "../page-structure";
import { ANSWER_LINES, EMPTY_STATE_LINES, THREADS_WORDS } from "../page-words";
import { FailedReadLine } from "../slots/failed-read-line";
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

interface FailedRead {
  readonly id: string;
  readonly failure: number;
  readonly retry: () => void;
  readonly retrying: boolean;
}

export interface ChoiceView {
  readonly rows: readonly ThreadRecord[] | undefined;
  readonly left: number;
  readonly busy: boolean;
  readonly failed: readonly FailedRead[];
  readonly olderBuild: boolean;
}

interface RouteRead {
  readonly id: string;
  readonly key: QueryKey;
  readonly pages: readonly ThreadPage[] | undefined;
  readonly error: unknown;
  readonly failure: number;
  readonly fetching: boolean;
  readonly hasNext: boolean;
  readonly nextFailed: boolean;
  readonly refetchFailed: boolean;
  readonly next: () => void;
  readonly refetch: () => void;
}

function routeRead<P extends ThreadPage>(
  id: string,
  key: QueryKey,
  query: UseInfiniteQueryResult<InfiniteData<P, unknown>, unknown>
): RouteRead {
  return {
    error: query.error,
    failure: query.errorUpdateCount,
    fetching: query.isFetching,
    hasNext: query.hasNextPage,
    id,
    key,
    next: () => void query.fetchNextPage({ cancelRefetch: false }),
    nextFailed: query.isFetchNextPageError,
    pages: query.data?.pages,
    refetch: () => void query.refetch(),
    refetchFailed: query.isRefetchError,
  };
}

function failedRoute(route: RouteRead): FailedRead[] {
  if (route.error === null || isNotOfferedYet(route.error)) return [];
  if (route.pages === undefined || route.refetchFailed) {
    return [
      { failure: route.failure, id: route.id, retry: route.refetch, retrying: route.fetching },
    ];
  }
  return route.nextFailed
    ? [{ failure: route.failure, id: route.id, retry: route.next, retrying: route.fetching }]
    : [];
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
  const queryClient = useQueryClient();
  const answered = routes.filter(
    (route) =>
      route.pages !== undefined ||
      (route.error === null && route.failure === 0) ||
      isNotOfferedYet(route.error)
  );
  const whole = useRef(false);
  const merged = mergeThreads({
    mine,
    routes: answered.map((route) => route.pages ?? []),
    shown: whole.current && shown > THREADS_PAGE ? Number.POSITIVE_INFINITY : shown,
  });
  useEffect(() => {
    if (!on) return;
    for (const at of merged.refill) {
      const route = answered[at];
      if (route?.hasNext === true && !route.fetching && !route.nextFailed) route.next();
    }
  });
  const drawn = on && answered.length > 0 && answered.every((route) => route.pages !== undefined);
  const refilling =
    merged.refill.length > 0 && merged.refill.every((at) => answered[at]?.nextFailed !== true);
  const refreshing = new Set(
    routes
      .filter((route) => {
        const query = queryClient.getQueryCache().find({ exact: true, queryKey: route.key });
        return route.fetching || (query !== undefined && owesRefresh(queryClient, query));
      })
      .map((route) => route.id)
  );
  const lastDrawn = useRef<DrawnRows | undefined>(undefined);
  const now: DrawnRows | undefined = !drawn
    ? undefined
    : refilling
      ? (lastDrawn.current ?? { routeOf: routeOfRecords(answered), rows: merged.rows })
      : keptThrough(
          { routeOf: routeOfRecords(answered), rows: merged.rows },
          lastDrawn.current,
          refreshing
        );
  useLayoutEffect(() => {
    if (now === undefined || refilling) return;
    lastDrawn.current = now;
    if (refreshing.size === 0) {
      whole.current =
        shown > THREADS_PAGE && merged.left === 0 && answered.length === routes.length;
    }
  });
  return {
    busy: refilling,
    failed: on ? routes.flatMap(failedRoute) : [],
    left: drawn && (refilling || merged.refill.length === 0) ? merged.left : 0,
    olderBuild: on && routes.some((route) => isNotOfferedYet(route.error)),
    rows: now?.rows,
  };
}

interface DrawnRows {
  readonly rows: readonly ThreadRecord[];
  readonly routeOf: ReadonlyMap<string, string>;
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
  return rows.length === fresh.rows.length ? fresh : { routeOf, rows };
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
  const reads = useQueries({
    queries: on
      ? unheld.map((row) => {
          const { select: _texts, ...read } = threadQuery(issueKey, row);
          return { ...read, enabled: heldSettled };
        })
      : [],
  });
  const fetched = new Map<string, readonly ThreadRecord[]>();
  const failed: FailedRead[] = [];
  for (const [at, row] of unheld.entries()) {
    const read = reads[at];
    if (read?.data !== undefined) {
      fetched.set(row.thread_id, recordsOf(read.data as ThreadSource));
    } else if (read?.isError === true) {
      fetched.set(row.thread_id, []);
      failed.push({
        failure: read.errorUpdateCount,
        id: `thread-${row.thread_id}`,
        retry: () => void read.refetch(),
        retrying: read.isFetching,
      });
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
  const lastWhole = useRef<DrawnPages | undefined>(undefined);
  const whole = on && rows !== undefined && ready === asked.length;
  useLayoutEffect(() => {
    if (whole) lastWhole.current = now;
  });
  const pages = whole || !on ? now : (lastWhole.current ?? now);
  return {
    busy: ready < asked.length,
    failed: on ? failed : [],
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

  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const login = viewer.data?.login;
  const replies = useQuery({ ...issueUnreadRepliesQuery(key), ...EVENT_FRESH });
  const state = useQuery({ ...userStateQuery(), ...EVENT_FRESH });
  const events = useInfiniteQuery({ ...threadEventsQuery(key), ...EVENT_FRESH });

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
    routeRead("comments", reads.comments.queryKey, useInfiniteQuery(reads.comments)),
    routeRead("messages", reads.messages.queryKey, useInfiniteQuery(reads.messages)),
    routeRead("asks", reads.asks.queryKey, useInfiniteQuery(reads.asks)),
  ];
  const mineOn = opened.has("mine") && login !== undefined;
  const mine = [
    routeRead(
      "mine-comments",
      reads.mineComments.queryKey,
      useInfiniteQuery({ ...reads.mineComments, enabled: mineOn })
    ),
    routeRead(
      "mine-messages",
      reads.mineMessages.queryKey,
      useInfiniteQuery({ ...reads.mineMessages, enabled: mineOn })
    ),
    routeRead(
      "mine-asks",
      reads.mineAsks.queryKey,
      useInfiniteQuery({ ...reads.mineAsks, enabled: mineOn })
    ),
  ];
  const agentsOn = opened.has("agents");
  const agents = [
    routeRead(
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
  const settled = all.every((route) => route.pages !== undefined || route.error !== null);
  const waitingView = useWaitingChoice({
    held,
    heldSettled: settled,
    issueKey: key,
    on: opened.has("waiting"),
    rows: waitingRows(replies.data, project),
    shown: shown.waiting,
  });

  const marks: MarkReads | undefined =
    login === undefined ||
    replies.data === undefined ||
    state.data === undefined ||
    events.data === undefined
      ? undefined
      : {
          events: events.data,
          issueKey: key,
          issueOpen: issue.closed_at === null,
          reader: login,
          replies: replies.data,
          state: state.data,
        };
  const markFailures: FailedRead[] = [
    { id: "viewer", query: viewer },
    { id: "replies", query: replies },
    { id: "state", query: state },
    { id: "events", query: events },
  ].flatMap(({ id, query }) =>
    query.data === undefined && query.isError
      ? [
          {
            failure: query.errorUpdateCount,
            id,
            retry: () => void query.refetch(),
            retrying: query.isFetching,
          },
        ]
      : []
  );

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
  ]) {
    if (!records.has(record.id)) records.set(record.id, record);
  }
  return {
    choice,
    choose,
    marks,
    records,
    reading: [...all, ...mine, ...agents].some((route) => route.fetching),
    settled,
    showNext,
    view: {
      ...on,
      failed: [...markFailures, ...on.failed],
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

function useRowLinks(listed: boolean): RefObject<HTMLOListElement | null> {
  const list = useRef<HTMLOListElement>(null);
  const navigate = useNavigate();
  const { hash, pathname, search } = useLocation();
  const here = `${pathname}${search}${hash}`;
  useEffect(() => {
    const rows = list.current;
    if (!listed || rows === null) return;
    const open = (event: MouseEvent) => {
      if (event.defaultPrevented || !isPlainClick(event)) return;
      const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
      if (!(anchor instanceof HTMLAnchorElement) || !rows.contains(anchor)) return;
      if (!opensInThisTab(anchor)) return;
      event.preventDefault();
      const to = anchor.getAttribute("href") ?? "";
      navigate(to, { replace: to === here });
    };
    rows.addEventListener("click", open);
    return () => rows.removeEventListener("click", open);
  }, [here, listed, navigate]);
  return list;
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
  const rowList = useRowLinks(
    view.rows !== undefined && view.rows.length > 0 && marks !== undefined
  );
  return (
    <div className="flex min-w-0 flex-col gap-3" data-thread-list="">
      <ThreadChoices choice={choice} onChoose={choose} />
      {view.failed.map((read) => (
        <FailedReadLine
          failure={read.failure}
          key={read.id}
          message={ANSWER_LINES.threads_unreadable}
          onRetry={read.retry}
          retrying={read.retrying}
        />
      ))}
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
        <ol className="min-w-0" ref={rowList}>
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
      <ShowNext busy={view.busy} left={view.left} onShow={showNext} />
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
