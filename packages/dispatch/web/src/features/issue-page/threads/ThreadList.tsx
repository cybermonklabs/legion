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
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { isNotOfferedYet } from "../../../api/client";
import { readState, useRefusedReads } from "../../../api/page-error";
import { userStateQuery, whoAmIQuery } from "../../../api/queries";
import { type FailedRead, failedRead } from "../../../api/query-client";
import type { IssueDetails, MyRepliesResponse, MyReplyRow } from "../../../api/types";
import { type ButtonRead, errorOf, ownRead, retryPages } from "../../../components/read-button";
import { focusVisibleRing, pageLineBorder, pageMutedText } from "../../../theme/shell-classes";
import { threadQuery } from "../../dashboard/ThreadItem";
import { dashboardRepliesQuery, isDaemon } from "../../dashboard/unread-replies";
import { threadEventsQuery } from "../../issue-threads/thread-events";
import { useThreadItemRecovery } from "../../issue-threads/thread-item-recovery";
import { useAgentText } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { EVENT_FRESH, standsFailed } from "../../refs/reference-target";
import { referenceReadKeys } from "../../refs/target-id";
import { agentRoleWord } from "../agent-role";
import { pageChrome } from "../page-structure";
import { ANSWER_LINES, EMPTY_STATE_LINES, THREADS_WORDS } from "../page-words";
import { FailedReadLine } from "../slots/failed-read-line";
import { ShowNext } from "./ShowNext";
import { FIRST_CHOICE, type ThreadChoice, ThreadChoices } from "./ThreadChoices";
import { ThreadRow } from "./ThreadRow";
import { type MarkReads, recordMark } from "./thread-marks";
import { mergeThreads, type ThreadPage } from "./thread-merge";
import {
  askThreadsQuery,
  commentThreadsQuery,
  messageThreadsQuery,
  THREADS_PAGE,
} from "./thread-reads";
import {
  type ListedThreadRecord,
  type ThreadRecord,
  type ThreadSource,
  threadRecords,
} from "./thread-records";
import { type RowNames, threadRow } from "./thread-row";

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
  readonly id: string;
  readonly failure: number;
  readonly retry: () => void;
  readonly retrying: boolean;
  readonly stateNow?: ButtonRead["stateNow"];
}

export interface ChoiceView {
  readonly rows: readonly ListedThreadRecord[] | undefined;
  readonly left: number;
  readonly busy: boolean;
  readonly failed: readonly FailedLine[];
  readonly next: readonly ButtonRead[];
  readonly nextAgain?: () => void;
  readonly olderBuild: boolean;
}

interface RouteRead {
  readonly id: string;
  readonly pages: readonly ThreadPage[] | undefined;
  readonly queryKey: QueryKey;
  readonly error: unknown;
  readonly ended: unknown;
  readonly failure: number;
  readonly fetching: boolean;
  readonly hasNext: boolean;
  readonly nextFailed: boolean;
  readonly refetchFailed: boolean;
  readonly refused: boolean;
  readonly next: () => void;
  readonly retry: () => void;
}

function routeRead<P extends ThreadPage>(
  id: string,
  queryKey: QueryKey,
  query: UseInfiniteQueryResult<InfiniteData<P, unknown>, unknown>,
  failed: FailedRead | undefined,
  retry: () => void,
  refused: boolean
): RouteRead {
  return {
    ended: query.error,
    error: failed?.error ?? query.error ?? null,
    failure: query.errorUpdateCount,
    fetching: query.fetchStatus !== "idle",
    hasNext: !refused && query.hasNextPage,
    id,
    next: () => void query.fetchNextPage({ cancelRefetch: false }),
    nextFailed: query.isFetchNextPageError,
    pages: refused ? [] : query.data?.pages,
    queryKey,
    refetchFailed: failed !== undefined && !failed.nextPage,
    refused,
    retry,
  };
}

function failedRoute(route: RouteRead): FailedLine[] {
  if (isNotOfferedYet(route.error)) return [];
  if (
    route.refused ||
    (route.pages === undefined ? route.failure > 0 : route.refetchFailed) ||
    route.nextFailed
  ) {
    return [
      {
        error: route.error,
        failure: route.failure,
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
  const merged = mergeThreads({ mine, routes, shown });
  useEffect(() => {
    if (!on) return;
    for (const at of merged.refill) {
      const route = routes[at];
      if (route?.hasNext === true && !route.fetching && !route.nextFailed) route.next();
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

function heldThreads(
  routes: readonly RouteRead[]
): ReadonlyMap<string, readonly ListedThreadRecord[]> {
  const held = new Map<string, readonly ListedThreadRecord[]>();
  for (const route of routes) {
    for (const page of route.pages ?? []) {
      for (const source of page.threads ?? []) {
        const records = threadRecords(source);
        const thread = records[0]?.thread;
        if (thread !== undefined && !held.has(thread)) {
          held.set(
            thread,
            records.map((record) => ({ ...record, queryKey: route.queryKey }))
          );
        }
      }
    }
  }
  return held;
}

interface DrawnPages {
  readonly rows: readonly ListedThreadRecord[];
  readonly left: number;
}

function useWaitingChoice({
  held,
  heldSettled,
  issueKey,
  on,
  readable,
  rows,
  shown,
}: {
  readonly held: ReadonlyMap<string, readonly ListedThreadRecord[]>;
  readonly heldSettled: boolean;
  readonly issueKey: string;
  readonly on: boolean;
  readonly readable: (record: ListedThreadRecord) => boolean;
  readonly rows: readonly MyReplyRow[] | undefined;
  readonly shown: number;
}): ChoiceView & { readonly read: readonly ListedThreadRecord[] } {
  const client = useQueryClient();
  const refused = useRefusedReads();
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
  const fetched = new Map<string, readonly ListedThreadRecord[]>();
  const failed: FailedLine[] = [];
  for (const [at, row] of unheld.entries()) {
    const read = reads[at];
    const { queryKey } = threadQuery(issueKey, row);
    const blocked = refused([queryKey]);
    if (read?.data !== undefined && !blocked) {
      fetched.set(
        row.thread_id,
        threadRecords(read.data as ThreadSource).map((record) => ({ ...record, queryKey }))
      );
    } else if (read !== undefined && (blocked || standsFailed(read))) {
      fetched.set(row.thread_id, []);
      failed.push({
        error: blocked ? readState(client, queryKey).error : read.error,
        failure: read.errorUpdateCount,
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
    if (whole) lastWhole.current = now;
    else if (lastWhole.current !== undefined) {
      lastWhole.current = { ...lastWhole.current, rows: lastWhole.current.rows.filter(readable) };
    }
  });
  const pages = whole || !on ? now : (lastWhole.current ?? now);
  return {
    busy: ready < asked.length,
    failed: on ? failed : [],
    left: pages?.left ?? 0,
    next: [],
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
  readonly records: ReadonlyMap<string, ListedThreadRecord>;
  readonly readable: (record: ThreadRecord & { readonly queryKey?: QueryKey }) => boolean;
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

  const queryClient = useQueryClient();
  const refused = useRefusedReads();
  const route = <P extends ThreadPage>(
    id: string,
    query: UseInfiniteQueryResult<InfiniteData<P, unknown>, unknown>,
    { queryKey }: { readonly queryKey: QueryKey }
  ) =>
    routeRead(
      id,
      queryKey,
      query,
      failedRead(queryClient, queryKey),
      retryPages(query, queryClient, queryKey),
      refused([queryKey])
    );
  const comments = commentThreadsQuery(key);
  const messages = messageThreadsQuery(key, "in");
  const asks = askThreadsQuery(key);
  const all = [
    route("comments", useInfiniteQuery(comments), comments),
    route("messages", useInfiniteQuery(messages), messages),
    route("asks", useInfiniteQuery(asks), asks),
  ];
  const mineOn = opened.has("mine") && login !== undefined;
  const mineComments = commentThreadsQuery(key, login);
  const mineMessages = messageThreadsQuery(key, "in", login);
  const mineAsks = askThreadsQuery(key, login);
  const mine = [
    route("mine-comments", useInfiniteQuery({ ...mineComments, enabled: mineOn }), mineComments),
    route("mine-messages", useInfiniteQuery({ ...mineMessages, enabled: mineOn }), mineMessages),
    route("mine-asks", useInfiniteQuery({ ...mineAsks, enabled: mineOn }), mineAsks),
  ];
  const agentsOn = opened.has("agents");
  const agentMessages = messageThreadsQuery(key, "none");
  const agents = [
    route("agents", useInfiniteQuery({ ...agentMessages, enabled: agentsOn }), agentMessages),
  ];
  useThreadItemRecovery(key, [
    comments.queryKey,
    messages.queryKey,
    asks.queryKey,
    ...(mineOn ? [mineComments.queryKey, mineMessages.queryKey, mineAsks.queryKey] : []),
    ...(agentsOn ? [agentMessages.queryKey] : []),
  ]);

  const readable: ThreadLists["readable"] = (record) =>
    !refused([
      ...(record.queryKey === undefined ? [] : [record.queryKey]),
      ...referenceReadKeys({ id: record.id, key, kind: record.kind }),
      ...(record.id === record.thread
        ? []
        : referenceReadKeys({
            id: record.thread,
            key,
            kind: record.kind === "comment" && record.root.ask_id !== null ? "ask" : record.kind,
          })),
    ]);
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
    readable,
    rows: refused([dashboardRepliesQuery(key).queryKey]) ? [] : waitingRows(replies.data, project),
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
  const markFailures: FailedLine[] = [
    { id: "viewer", query: viewer },
    { id: "replies", query: replies },
    { id: "state", query: state },
    { id: "events", query: events },
  ].flatMap(({ id, query }) =>
    standsFailed(query)
      ? [
          {
            error: query.error,
            failure: query.errorUpdateCount,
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
  const records = new Map<string, ListedThreadRecord>();
  for (const record of [
    ...[...held.values()].flat(),
    ...waitingView.read,
    ...(agentsView.rows ?? []),
  ]) {
    if (readable(record) && !records.has(record.id)) records.set(record.id, record);
  }
  return {
    choice,
    choose,
    marks,
    records,
    reading: [...all, ...mine, ...agents].some((route) => route.fetching),
    readable,
    settled,
    showNext,
    view: {
      ...on,
      failed: [...markFailures, ...on.failed],
      rows: marks === undefined ? undefined : on.rows?.filter(readable),
    },
  };
}

const EMPTY_LINES: Readonly<Record<ThreadChoice, string>> = {
  agents: EMPTY_STATE_LINES.threads_agents,
  all: EMPTY_STATE_LINES.threads,
  mine: EMPTY_STATE_LINES.threads_mine,
  waiting: EMPTY_STATE_LINES.threads_waiting,
};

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
  return (
    <div className="flex min-w-0 flex-col gap-3" data-thread-list="">
      <ThreadChoices choice={choice} onChoose={choose} />
      {view.failed.map((read) => (
        <FailedReadLine
          error={read.error}
          failure={read.failure}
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
        <ol className="min-w-0">
          {view.rows.map((record) => (
            <ThreadRow
              href={buildIssuePath({ key: issue.key, kind: "threads", record: record.id })}
              issueKey={issue.key}
              key={record.id}
              mark={recordMark(record, marks)}
              record={record}
              text={threadRow(record, names)}
            />
          ))}
        </ol>
      )}
      <ShowNext
        busy={view.busy}
        error={errorOf(view.next)}
        left={view.left}
        onShow={view.nextAgain ?? showNext}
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
