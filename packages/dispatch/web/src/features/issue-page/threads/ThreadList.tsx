import type { IssueDetails, MyRepliesResponse, MyReplyRow } from "@legion/contracts";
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
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { issueCheckInQuery } from "../../../api/check-ins";
import { type IssueCheckIn, isNotOfferedYet } from "../../../api/client";
import { type RowAnswer, readState, useRowAnswers } from "../../../api/page-error";
import { userStateQuery, whoAmIQuery } from "../../../api/queries";
import { type FailedRead, failedRead } from "../../../api/query-client";
import { backgroundRead, readContext, readingAs } from "../../../api/read-purpose";
import { type ButtonRead, errorOf, ownRead, retryPages } from "../../../hooks/read-button";
import { useRowReads } from "../../../hooks/row-reads";
import { pageMutedText } from "../../../theme/shell-classes";
import { threadQuery } from "../../dashboard/ThreadItem";
import { dashboardRepliesQuery, isDaemon } from "../../dashboard/unread-replies";
import { threadEventsQuery } from "../../issue-threads/thread-events";
import { useAgentText } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { EVENT_FRESH } from "../../refs/reference-queries";
import { standsFailed } from "../../refs/reference-target";
import { agentRoleWord } from "../agent-role";
import { controlOrRow, useFirstNewRow } from "../first-new-row";
import { PageButton } from "../PageButton";
import { pageChrome, pressLine } from "../page-structure";
import { ANSWER_LINES, DASHBOARD_WORDS, EMPTY_STATE_LINES, THREADS_WORDS } from "../page-words";
import { ShowNext } from "../ShowNext";
import { RefusedReadLine } from "../slots/failed-read-line";
import { FIRST_CHOICE, type ThreadChoice, ThreadChoices } from "./ThreadChoices";
import { ThreadRow } from "./ThreadRow";
import { type MarkReads, recordMark } from "./thread-marks";
import { mergeThreads, type ThreadPage } from "./thread-merge";
import { askThreadsQuery, commentThreadsQuery, THREADS_PAGE } from "./thread-reads";
import { type ThreadRecord, type ThreadSource, threadRecords } from "./thread-records";
import { type RowNames, threadRow } from "./thread-row";

export function useRowNames(
  project: string,
  records: readonly ThreadRecord[] | undefined
): RowNames {
  const source = JSON.stringify(
    records?.map((record) => record.writes.map(({ author }) => [author.kind, author.id])) ?? []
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

function waitingRows(
  replies: Pick<MyRepliesResponse, "rows"> | undefined,
  project: string
): readonly MyReplyRow[] | undefined {
  return replies === undefined
    ? undefined
    : (replies.rows ?? []).filter((row) => !isDaemon(row.root_author, project));
}

export function useWaitingCount(issueKey: string, project: string): number | undefined {
  return useQuery({
    ...dashboardRepliesQuery(issueKey),
    ...EVENT_FRESH,
    select: (replies) => waitingRows(replies, project)?.length,
  }).data;
}

interface FailedLine {
  readonly error: unknown;
  readonly hashes: readonly string[];
  readonly id: string;
  readonly failure: number;
  readonly retry: () => void;
  readonly retrying: boolean;
  readonly stateNow?: ButtonRead["stateNow"];
}

export interface ChoiceView {
  readonly rows: readonly ThreadRecord[] | undefined;
  readonly left: number;
  readonly busy: boolean;
  readonly failed: readonly FailedLine[];
  readonly next: readonly ButtonRead[];
  readonly nextAgain?: () => void;
  readonly olderBuild: boolean;
}

interface RouteRead {
  readonly hash: string;
  readonly id: string;
  readonly pages: readonly ThreadPage[] | undefined;
  readonly error: unknown;
  readonly ended: unknown;
  readonly failure: number;
  readonly fetching: boolean;
  readonly hasNext: boolean;
  readonly nextFailed: boolean;
  readonly next: () => void;
  readonly retry: () => void;
}

function routeRead<P extends ThreadPage>(
  id: string,
  query: RowAnswer<UseInfiniteQueryResult<InfiniteData<P, unknown>, unknown>>,
  hash: string,
  failed: FailedRead | undefined,
  retry: () => void
): RouteRead {
  return {
    ended: query.error,
    error: failed?.error ?? query.error ?? null,
    failure: query.errorUpdateCount,
    fetching: query.fetchStatus !== "idle",
    hasNext: query.hasNextPage,
    hash,
    id,
    next: () => void query.fetchNextPage({ cancelRefetch: false }),
    nextFailed: query.isFetchNextPageError,
    pages: query.data?.pages,
    retry,
  };
}

function failedRoute(route: RouteRead): FailedLine[] {
  if (isNotOfferedYet(route.error)) return [];
  if ((route.pages === undefined && route.failure > 0) || route.nextFailed) {
    return [
      {
        error: route.error,
        failure: route.failure,
        hashes: [route.hash],
        id: route.id,
        retry: route.retry,
        retrying: route.fetching,
      },
    ];
  }
  return [];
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
  const merged = mergeThreads({ mine, routes: routes.map((route) => route.pages ?? []), shown });
  const filled = useRef<number | undefined>(undefined);
  useEffect(() => {
    if (!on) return;
    if (merged.refill.length === 0) filled.current = shown;
    const context = filled.current === shown ? backgroundRead() : readContext(false);
    for (const at of merged.refill) {
      const route = routes[at];
      if (route?.hasNext === true && !route.fetching && !route.nextFailed)
        readingAs(context, route.next);
    }
  });
  const drawn = on && routes.every((route) => route.pages !== undefined);
  const wanted = merged.refill.flatMap((at) => routes[at] ?? []);
  const stopped = wanted.filter((route) => route.nextFailed && !route.fetching);
  return {
    busy: wanted.length > stopped.length,
    failed: on ? routes.flatMap(failedRoute) : [],
    left: drawn ? merged.left : 0,
    next: wanted.map((route) =>
      ownRead(route.fetching, route.nextFailed ? route.ended : undefined)
    ),
    ...(stopped.length === 0
      ? {}
      : {
          nextAgain: () => {
            for (const route of stopped) route.next();
          },
        }),
    olderBuild: on && routes.some((route) => isNotOfferedYet(route.error)),
    rows: drawn ? merged.rows : undefined,
  };
}

function heldThreads(routes: readonly RouteRead[]): ReadonlyMap<string, readonly ThreadRecord[]> {
  const held = new Map<string, readonly ThreadRecord[]>();
  for (const route of routes) {
    for (const page of route.pages ?? []) {
      for (const source of page.threads ?? []) {
        const records = threadRecords(source);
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
  on,
  rows,
  shown,
}: {
  readonly held: ReadonlyMap<string, readonly ThreadRecord[]>;
  readonly heldSettled: boolean;
  readonly on: boolean;
  readonly rows: readonly MyReplyRow[] | undefined;
  readonly shown: number;
}): ChoiceView & {
  readonly read: readonly ThreadRecord[];
  readonly readKeys: readonly QueryKey[];
} {
  const client = useQueryClient();
  const asked = (rows ?? []).slice(0, shown);
  const unheld = on ? asked.filter((row) => !held.has(row.thread_id)) : [];
  const reads = useQueries({
    queries: on
      ? unheld.map((row) => {
          const { select: _texts, ...read } = threadQuery(row);
          return { ...read, enabled: heldSettled };
        })
      : [],
  });
  const threadKeys = unheld.map((row) => threadQuery(issueKey, row).queryKey);
  const rowAnswer = useRowAnswers(threadKeys);
  const fetched = new Map<string, readonly ThreadRecord[]>();
  const stood = useRef(new Set<string>());
  const failed: FailedLine[] = [];
  for (const [at, row] of unheld.entries()) {
    const { [at]: queryKey } = threadKeys;
    const { [at]: query } = reads;
    if (query === undefined || queryKey === undefined) continue;
    const read = rowAnswer(queryKey, query);
    if (read.data !== undefined) {
      fetched.set(row.thread_id, threadRecords(read.data as ThreadSource));
    } else if (standsFailed(read)) {
      fetched.set(row.thread_id, []);
      failed.push({
        error: read.error,
        failure: read.errorUpdateCount,
        hashes: stood.current.has(row.thread_id) ? [hashKey(queryKey)] : [],
        id: `thread-${row.thread_id}`,
        retry: () => void read.refetch(),
        retrying: read.fetchStatus !== "idle",
        stateNow: () => readState(client, queryKey),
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
    if (whole || rows === undefined) lastWhole.current = now;
    for (const { thread } of now?.rows ?? []) stood.current.add(thread);
  });
  const pages = whole || !on || rows === undefined ? now : (lastWhole.current ?? now);
  return {
    busy: ready < asked.length,
    failed: on ? failed : [],
    left: pages?.left ?? 0,
    next: [],
    olderBuild: false,
    read: unheld.flatMap((row) => fetched.get(row.thread_id) ?? []),
    readKeys: threadKeys,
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
  const replies = useQuery({ ...dashboardRepliesQuery(key), ...EVENT_FRESH });
  const state = useQuery({ ...userStateQuery(), ...EVENT_FRESH });
  const events = useInfiniteQuery({ ...threadEventsQuery(key), ...EVENT_FRESH });

  const comments = commentThreadsQuery(key);
  const messages = messageThreadsQuery(key, "in");
  const asks = askThreadsQuery(key);
  const mineComments = commentThreadsQuery(key, login);
  const mineMessages = messageThreadsQuery(key, "in", login);
  const mineAsks = askThreadsQuery(key, login);
  const agentMessages = messageThreadsQuery(key, "none");
  const rowAnswer = useRowAnswers(
    [
      comments,
      messages,
      asks,
      mineComments,
      mineMessages,
      mineAsks,
      agentMessages,
      dashboardRepliesQuery(key),
    ].map(({ queryKey }) => queryKey)
  );
  const queryClient = useQueryClient();
  const route = <P extends ThreadPage>(
    id: string,
    query: UseInfiniteQueryResult<InfiniteData<P, unknown>, unknown>,
    { queryKey }: { readonly queryKey: QueryKey }
  ) =>
    routeRead(
      id,
      rowAnswer(queryKey, query),
      hashKey(queryKey),
      failedRead(queryClient, queryKey),
      retryPages(query, queryClient, queryKey)
    );
  const all = [
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
    route("comments", useInfiniteQuery(comments), comments),
    route("messages", useInfiniteQuery(messages), messages),
    route("asks", useInfiniteQuery(asks), asks),
  ];
  const mineOn = opened.has("mine") && login !== undefined;
  const mine = [
    route("mine-comments", useInfiniteQuery({ ...mineComments, enabled: mineOn }), mineComments),
    route("mine-messages", useInfiniteQuery({ ...mineMessages, enabled: mineOn }), mineMessages),
    route("mine-asks", useInfiniteQuery({ ...mineAsks, enabled: mineOn }), mineAsks),
  ];
  const agentsOn = opened.has("agents");
  const agents = [
    route("agents", useInfiniteQuery({ ...agentMessages, enabled: agentsOn }), agentMessages),
=======
    routeRead("comments", useInfiniteQuery(commentThreadsQuery(key, "in"))),
    routeRead("asks", useInfiniteQuery(askThreadsQuery(key))),
  ];
  const mineOn = opened.has("mine") && login !== undefined;
  const mine = [
    routeRead(
      "mine-comments",
      useInfiniteQuery({ ...commentThreadsQuery(key, "in", login), enabled: mineOn })
    ),
    routeRead("mine-asks", useInfiniteQuery({ ...askThreadsQuery(key, login), enabled: mineOn })),
  ];
  const agentsOn = opened.has("agents");
  const agents = [
    routeRead(
      "agents",
      useInfiniteQuery({ ...commentThreadsQuery(key, "none"), enabled: agentsOn })
    ),
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  ];

  const allView = useMergedChoice({ on: true, routes: all, shown: shown.all });
  const mineView = useMergedChoice({
    mine: login,
    on: mineOn,
    routes: mine,
    shown: shown.mine,
  });
  const agentsView = useMergedChoice({ on: agentsOn, routes: agents, shown: shown.agents });
  const waitingReplies = rowAnswer(dashboardRepliesQuery(key).queryKey, replies);
  const held = heldThreads(mineOn ? [...all, ...mine] : all);
  const settled = all.every((route) => route.pages !== undefined || route.error !== null);
  const waitingView = useWaitingChoice({
    held,
    heldSettled: settled,
    on: opened.has("waiting"),
    rows: waitingRows(waitingReplies.data, project),
    shown: shown.waiting,
  });

  const choiceReads: Readonly<Record<ThreadChoice, readonly QueryKey[]>> = {
    agents: [agentMessages.queryKey],
    all: [],
    mine: [mineComments.queryKey, mineMessages.queryKey, mineAsks.queryKey],
    waiting: [dashboardRepliesQuery(key).queryKey, ...waitingView.readKeys],
  };
  useRowReads([comments.queryKey, messages.queryKey, asks.queryKey, ...choiceReads[choice]]);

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
  const markFailures: FailedLine[] = [
    { id: "viewer", of: whoAmIQuery(), query: viewer },
    {
      id: "replies",
      of: dashboardRepliesQuery(key),
      query: choice === "waiting" ? waitingReplies : replies,
    },
    { id: "state", of: userStateQuery(), query: state },
    { id: "events", of: threadEventsQuery(key), query: events },
  ].flatMap(({ id, of, query }) =>
    standsFailed(query)
      ? [
          {
            error: query.error,
            failure: query.errorUpdateCount,
            hashes: [hashKey(of.queryKey)],
            id,
            retry: () => void query.refetch(),
            retrying: query.fetchStatus !== "idle",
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
      left: marks === undefined ? 0 : on.left,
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

function recordCheckIn(
  record: ThreadRecord,
  checkIn: IssueCheckIn | null | undefined
): "active" | "paused" | undefined {
  if (checkIn === null || checkIn === undefined) return undefined;
  const here = record.kind === "comment" && record.thread === checkIn.thread_id;
  return here ? checkIn.state : undefined;
}

export function ThreadList({
  issue,
  lastOpened,
  lastOpenedLink,
  lists,
  newThread,
  onNewThread,
}: {
  readonly issue: IssueDetails;
  readonly lastOpened: string | undefined;
  readonly lastOpenedLink: RefObject<HTMLAnchorElement | null>;
  readonly lists: ThreadLists;
  readonly newThread: RefObject<HTMLButtonElement | null>;
  readonly onNewThread: () => void;
}): ReactNode {
  const { choice, choose, marks, showNext, view } = lists;
  const names = useRowNames(issue.project, view.rows);
  const { control, list } = useFirstNewRow<HTMLOListElement>({
    busy: view.busy,
    onShow: view.nextAgain ?? showNext,
    rows: view.rows?.map((record) => record.id) ?? [],
    stays: () => newThread.current,
    stopOf: controlOrRow,
  });
  const checkIn = useQuery({ ...issueCheckInQuery(issue.key), ...EVENT_FRESH }).data?.check_in;
  return (
    <div className="flex min-w-0 flex-col gap-3" data-thread-list="">
      <ThreadChoices choice={choice} onChoose={choose} />
      {view.failed.map((read) => (
        <RefusedReadLine
          error={read.error}
          failure={read.failure}
          hashes={read.hashes}
          key={read.id}
          message={ANSWER_LINES.threads_unreadable}
          onRetry={read.retry}
          retrying={read.retrying}
          stateNow={read.stateNow}
        />
      ))}
      {view.olderBuild ? (
        <p className={`text-sm ${pageMutedText}`} role="status" {...pageChrome}>
          {ANSWER_LINES.threads_older_build}
        </p>
      ) : null}
      {view.rows === undefined || marks === undefined ? null : view.rows.length === 0 ? (
        view.failed.length === 0 ? (
          <p className={`text-sm ${pageMutedText}`} {...pageChrome}>
            {EMPTY_LINES[choice]}
          </p>
        ) : null
      ) : (
        <ol className="min-w-0" ref={list}>
          {view.rows.map((record) => (
            <ThreadRow
              checkIn={recordCheckIn(record, checkIn)}
              href={buildIssuePath({ key: issue.key, kind: "threads", record: record.id })}
              issueKey={issue.key}
              key={record.id}
              mark={recordMark(record, marks)}
              record={record}
              ref={record.id === lastOpened ? lastOpenedLink : undefined}
              text={threadRow(record, names)}
            />
          ))}
        </ol>
      )}
      <ShowNext
        {...control}
        error={errorOf(view.next)}
        label={DASHBOARD_WORDS.next_twenty}
        left={view.left}
        variant="secondary"
      />
      <div className={`flex ${pressLine}`}>
        <PageButton onClick={onNewThread} ref={newThread} variant="secondary" wrap>
          {THREADS_WORDS.new_thread}
        </PageButton>
      </div>
    </div>
  );
}
