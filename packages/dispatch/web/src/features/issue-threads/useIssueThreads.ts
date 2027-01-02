import type {
  AskRead,
  CommentRead,
  Handoff,
  HandoffSummary,
  InboxRow,
  MessageRead,
  MyReplyRow,
} from "@legion/contracts";
import {
  hashKey,
  infiniteQueryOptions,
  type QueryKey,
  replaceEqualDeep,
  type UseQueryResult,
  useInfiniteQuery,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState } from "react";
import { api, isMissingOrForbidden } from "../../api/client";
import {
  readFailed,
  usePageReads,
  useReadState,
  useReadStates,
  useRowAnswers,
} from "../../api/page-error";
import {
  handoffQuery,
  handoffsQuery,
  inboxQuery,
  myRepliesOwnerQuery,
  userStateQuery,
} from "../../api/queries";
import { pageRetry } from "../../api/query-client";
import { backgroundRead, readingAs } from "../../api/read-purpose";
import {
  type ButtonRead,
  nextPageRead,
  ownRead,
  type ReadRetry,
  readOut,
} from "../../hooks/read-button";
import { issueProject } from "../../lib/issue-key";
import type { PageRead } from "../../lib/page-read";
import { compareTimestamps } from "../../lib/timestamps";
import { isClosedComment } from "../conversation/conversation-model";
import { dashboardRepliesQuery, isDaemon } from "../dashboard/unread-replies";
import { isDecisionAsk } from "../inbox/ask-decision";
import { type InboxListRow, rowLastActivityAt } from "../inbox/list-row";
import { stateForIssue } from "../issue/pins";
import { EVENT_FRESH } from "../refs/reference-queries";
import { askQuery, commentQuery, messageQuery } from "../refs/reference-target";
import {
  type HandoffHead,
  type HandoffRow,
  handoffPosition,
  placeHandoffs,
  type ThreadsRow,
} from "./handoff-rows";
import {
  askReadRow,
  comparePositions,
  type IssueOfThreads,
  type IssueThreadSource,
  type IssueThreadStream,
  inboxAskThread,
  issueAskRow,
  issueEventMarks,
  issueThreadRow,
  mergeIssueThreads,
  threadPosition,
  withIssuePriority,
} from "./issue-thread-rows";
import { threadEventsQuery } from "./thread-events";
import type { ThreadsSection } from "./threads-view";
import { waitingAsks, waitingRows } from "./waiting";

export const ISSUE_THREADS_PAGE = 20;

const TAB_READ = "issue-threads";

interface ThreadNarrowing {
  readonly author?: string;
  readonly person: "in" | "none";
}

export const issueCommentThreadsQuery = (
  key: string,
  author?: string,
  person: ThreadNarrowing["person"] = "in"
) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["comments", key, "threads", TAB_READ, { author: author ?? null, person }],
    queryFn: ({ pageParam }) =>
      api.listCommentThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: ISSUE_THREADS_PAGE,
        person,
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export const issueMessageThreadsQuery = (key: string, narrowing: ThreadNarrowing) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: [
      "issue-messages",
      key,
      "threads",
      TAB_READ,
      { author: narrowing.author ?? null, person: narrowing.person },
    ],
    queryFn: ({ pageParam }) =>
      api.listMessageThreads(key, {
        ...narrowing,
        before: pageParam ?? undefined,
        limit: ISSUE_THREADS_PAGE,
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export const issueAskThreadsQuery = (key: string, author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["asks", key, "threads", TAB_READ, { author: author ?? null }],
    queryFn: ({ pageParam }) =>
      api.listAskThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: ISSUE_THREADS_PAGE,
        thread: "1",
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

/** The reads the Threads tab's rows come from, as key prefixes. */
export function issueThreadLists(key: string): readonly QueryKey[] {
  return [
    ["comments", key, "threads", TAB_READ],
    ["issue-messages", key, "threads", TAB_READ],
    ["asks", key, "threads", TAB_READ],
    handoffsQuery(key).queryKey,
    dashboardRepliesQuery(key).queryKey,
    inboxQuery().queryKey,
  ];
}

export interface IssueThreadEntry {
  readonly facts?: InboxListRow;
  readonly position?: string;
  readonly row: InboxListRow;
  readonly thread: MyReplyRow;
  readonly unread?: boolean;
}

export interface IssueHandoffEntry {
  readonly facts?: undefined;
  readonly row: HandoffRow;
  readonly thread?: undefined;
  readonly unread?: undefined;
}

export type IssueThreadsEntry = IssueThreadEntry | IssueHandoffEntry;

export function isHandoffEntry(entry: IssueThreadsEntry): entry is IssueHandoffEntry {
  return entry.row.kind === "handoff";
}

export function entryRecord(entry: IssueThreadsEntry): string {
  return isHandoffEntry(entry) ? entry.row.handoff.id : entry.thread.thread_id;
}

export function entryPosition(entry: IssueThreadsEntry): string {
  if (isHandoffEntry(entry)) return handoffPosition(entry.row.handoff);
  return entry.position ?? threadPosition(entryAt(entry), entry.thread.thread_id);
}

type PageReadRetry = Omit<ReadRetry, "reads"> & {
  readonly reads: readonly (ButtonRead & Pick<PageRead, "hash" | "replaced" | "stateNow">)[];
};

export interface IssueThreadList {
  readonly closed: ReadonlySet<string>;
  readonly detailFailed: boolean;
  readonly partFailed: boolean;
  readonly error: boolean;
  readonly left: number | undefined;
  readonly listed: ReadonlyMap<string, AskRead>;
  readonly loadingMore: boolean;
  readonly refusedKinds: string;
  readonly moreFailed: boolean;
  readonly more: (() => void) | undefined;
  readonly moreReads: readonly ButtonRead[];
  readonly handoffsWaiting: boolean;
  readonly pending: boolean;
  readonly refreshFailed: boolean;
  readonly retry: PageReadRetry;
  readonly openUnlisted: boolean;
  readonly rows: readonly IssueThreadsEntry[];
  readonly settled: boolean;
  readonly waiting: number | undefined;
}

export function waitingEntries(
  issue: IssueOfThreads,
  replies: readonly MyReplyRow[] | null,
  asks: readonly InboxRow[],
  viewer: string | undefined,
  askRoots: ReadonlyMap<string, InboxRow> = new Map()
): IssueThreadEntry[] {
  const ours = waitingAsks(issue.key, asks, viewer);
  const askIds = new Set(ours.map((ask) => ask.id));
  const entries: IssueThreadEntry[] = [
    ...ours.map((ask): IssueThreadEntry => {
      const row: InboxListRow = { ask, kind: "ask" };
      return { row, thread: inboxAskThread(issue, ask, rowLastActivityAt(row)) };
    }),
    ...waitingRows(replies, issue.key)
      .filter((thread) => !askIds.has(thread.thread_id))
      .map((reply): IssueThreadEntry => {
        const thread = withIssuePriority(issue, reply);
        const ask = askRoots.get(thread.thread_id);
        return {
          ...(ask === undefined ? {} : { facts: { ask, kind: "ask" } }),
          row: { kind: "thread", thread },
          thread,
        };
      }),
  ];
  return entries.sort((a, b) => comparePositions(entryPosition(b), entryPosition(a)));
}

export function entryAt(entry: IssueThreadEntry): string {
  return entry.thread.reply.created_at;
}

function closedComments(sources: readonly IssueThreadSource[]): ReadonlySet<string> {
  return new Set(
    sources.flatMap((source) =>
      source.kind === "comment" && isClosedComment(source.row.comment)
        ? [source.row.comment.id]
        : []
    )
  );
}

export function useIssueThreads(
  issue: IssueOfThreads,
  section: ThreadsSection,
  viewer: string | undefined,
  open?: string
): IssueThreadList {
  const { key } = issue;
  const project = issueProject(key);
  const mine = section === "mine" ? viewer : undefined;
  const posts = section === "all" || mine !== undefined;
  const commentRead = issueCommentThreadsQuery(key, mine, section === "agents" ? "none" : "in");
  const messageRead = issueMessageThreadsQuery(
    key,
    section === "agents" ? { person: "none" } : { author: mine, person: "in" }
  );
  const askRead = issueAskThreadsQuery(key, mine);
  const repliesRead = dashboardRepliesQuery(key);
  const rowsOf = useRowAnswers([
    commentRead.queryKey,
    messageRead.queryKey,
    askRead.queryKey,
    repliesRead.queryKey,
    inboxQuery().queryKey,
  ]);
  const comments = rowsOf(
    commentRead.queryKey,
    useInfiniteQuery({ ...commentRead, enabled: posts || section === "agents" })
  );
  const messages = rowsOf(
    messageRead.queryKey,
    useInfiniteQuery({ ...messageRead, enabled: posts || section === "agents" })
  );
  const asks = rowsOf(askRead.queryKey, useInfiniteQuery({ ...askRead, enabled: posts }));
  const lostFirstPages = useLostFirstPages();
  const handoffs = useQuery({ ...handoffsQuery(key), enabled: section === "agents" });
  const marks = useQuery({ ...myRepliesOwnerQuery({ issue: key }), ...EVENT_FRESH });
  const replies = useQuery({ ...repliesRead, ...EVENT_FRESH });
  const inbox = useQuery(inboxQuery());
  const replyRows = replies.data?.rows;
  const inboxRows = inbox.data;
  const waitingLost =
    section === "waiting" &&
    [rowsOf(repliesRead.queryKey, replies), rowsOf(inboxQuery().queryKey, inbox)].some(lostRead);
  const rootThreads = useMemo(() => {
    if (section !== "waiting" || inboxRows === undefined) return [];
    const ours = new Set(waitingAsks(issue.key, inboxRows, viewer).map((ask) => ask.id));
    return waitingRows(replyRows ?? null, key).filter((thread) => !ours.has(thread.thread_id));
  }, [inboxRows, issue, key, replyRows, section, viewer]);
  const askRootQueries = rootThreads
    .filter((thread) => thread.kind === "ask")
    .map((thread) => ({ ...askQuery(thread.thread_id), ...EVENT_FRESH }));
  const commentRootQueries = rootThreads
    .filter((thread) => thread.kind === "comment")
    .map((thread) => ({ ...commentQuery(thread.thread_id), ...EVENT_FRESH }));
  const askRootReads = useQueries({ queries: askRootQueries });
  const commentRootReads = useQueries({ queries: commentRootQueries });
  const rootReads = [...askRootReads, ...commentRootReads];
  const askRoots = useMemo(() => {
    const at = new Map(rootThreads.map((thread) => [thread.thread_id, thread.reply.created_at]));
    return new Map(
      askRootReads.flatMap((read) =>
        read.data === undefined
          ? []
          : [
              [
                read.data.ask.id,
                askReadRow(issue, read.data, at.get(read.data.ask.id) ?? read.data.ask.created_at),
              ] as const,
            ]
      )
    );
  }, [askRootReads, issue, rootThreads]);
  const closedRoots = commentRootReads.flatMap((read) =>
    read.data !== undefined && isClosedComment(read.data.comment) ? [read.data.comment.id] : []
  );
  type PostRead = typeof comments | typeof messages | typeof asks;
  type PostReadName = "asks" | "comments" | "messages";
  const reads: readonly PostRead[] =
    section === "waiting"
      ? []
      : section === "agents"
        ? [comments, messages]
        : [comments, messages, asks];
  const commentSources = useMemo(
    (): IssueThreadSource[] | undefined =>
      comments.data?.pages.flatMap((page) =>
        (page.threads ?? [])
          .filter((row) => !isDaemon(row.comment.author, project))
          .map((row): IssueThreadSource => ({ kind: "comment", row }))
      ),
    [comments.data, project]
  );
  const waitingOn = reads.some(unanswered);
  const streamed = useMemo(():
    | {
        readonly from: readonly PostReadName[];
        readonly streams: readonly IssueThreadStream[];
      }
    | undefined => {
    if (section === "waiting" || (section === "mine" && mine === undefined) || waitingOn) {
      return undefined;
    }
    const drawn: { from: PostReadName; stream: IssueThreadStream }[] = [];
    if (commentSources !== undefined) {
      drawn.push({
        from: "comments",
        stream: {
          more: comments.hasNextPage,
          reach: comments.data?.pages.at(-1)?.before ?? undefined,
          sources: commentSources,
        },
      });
    }
    if (messages.data !== undefined) {
      drawn.push({
        from: "messages",
        stream: {
          more: messages.hasNextPage,
          reach: messages.data.pages.at(-1)?.before ?? undefined,
          sources: messages.data.pages.flatMap((page) =>
            (page.threads ?? []).map((row): IssueThreadSource => ({ kind: "message", row }))
          ),
        },
      });
    }
    if (section !== "agents" && asks.data !== undefined) {
      drawn.push({
        from: "asks",
        stream: {
          more: asks.hasNextPage,
          reach: asks.data.pages.at(-1)?.before ?? undefined,
          sources: asks.data.pages.flatMap((page) =>
            (page.threads ?? []).map((row): IssueThreadSource => ({ kind: "ask", row }))
          ),
        },
      });
    }
    return { from: drawn.map(({ from }) => from), streams: drawn.map(({ stream }) => stream) };
  }, [
    asks.data,
    asks.hasNextPage,
    commentSources,
    comments.data,
    comments.hasNextPage,
    messages.data,
    messages.hasNextPage,
    mine,
    section,
    waitingOn,
  ]);
  const postReads: Record<PostReadName, PostRead> = { asks, comments, messages };
  const streamReads = (streamed?.from ?? []).map((name) => postReads[name]);
  const markRows = Array.isArray(marks.data) ? undefined : marks.data?.rows;
  const askRows = useMemo(
    () =>
      new Map(
        section === "waiting" || section === "agents"
          ? []
          : (asks.data?.pages ?? [])
              .flatMap((page) => page.threads ?? [])
              .map((ask) => [ask.id, issueAskRow(issue, ask)] as const)
      ),
    [asks.data, issue, section]
  );
  const listed = useMemo(
    () =>
      new Map(
        (asks.data?.pages ?? []).flatMap((page) =>
          (page.threads ?? []).flatMap((row) => {
            const { last_activity_at: _activity, last_reply: _reply, thread, ...ask } = row;
            return thread === undefined ||
              thread === null ||
              ask.kind === "approval" ||
              (ask.approval !== undefined && ask.approval !== null) ||
              isDecisionAsk(ask)
              ? []
              : [[ask.id, { ...thread, ask }] as const];
          })
        )
      ),
    [asks.data]
  );
  const waiting = useMemo(
    () =>
      replyRows === undefined || inboxRows === undefined
        ? undefined
        : waitingEntries(issue, replyRows, inboxRows, viewer, askRoots),
    [askRoots, inboxRows, issue, replyRows, viewer]
  );
  const handoffRows = handoffs.data;
  const events = useInfiniteQuery({ ...threadEventsQuery(key), enabled: section !== "waiting" });
  const repliesWhole =
    marks.data !== undefined &&
    !Array.isArray(marks.data) &&
    marks.data.total <= (marks.data.rows ?? []).length;
  const eventPage = repliesWhole ? events.data?.pages[0] : undefined;
  const readState = useQuery(userStateQuery()).data;
  const lastRead =
    readState === undefined ? undefined : stateForIssue(readState, key).last_read_seq;
  const handoffsLost = section === "agents" && lostRead(handoffs);
  const handoffsWaiting = section === "agents" && unanswered(handoffs);
  const handoffsFirstRead = handoffsWaiting && !handoffs.isFetched;
  const streams = streamed?.streams;
  const merged = useMemo(():
    | {
        readonly next: readonly number[];
        readonly rows: readonly IssueThreadsEntry[];
        readonly unreached: number;
      }
    | undefined => {
    if (section === "waiting") {
      return waiting === undefined || waitingLost
        ? undefined
        : { next: [], rows: waiting, unreached: 0 };
    }
    if (streams === undefined || handoffsFirstRead) return undefined;
    const unread = new Map((markRows ?? []).map((row) => [row.thread_id, row]));
    const threads = mergeIssueThreads(issue, streams, unread);
    const marked = issueEventMarks(streams, eventPage, lastRead, viewer);
    const posts = threads.rows.map((thread, index): IssueThreadEntry => {
      const count = unread.has(thread.thread_id) ? 0 : (marked.get(thread.thread_id) ?? 0);
      const listed = count === 0 ? thread : { ...thread, unread: true, unread_count: count };
      const ask = askRows.get(thread.thread_id);
      return {
        position: threads.positions[index],
        row: ask === undefined ? { kind: "thread", thread: listed } : { ask, kind: "ask" },
        thread,
        ...(count === 0 ? {} : { unread: true }),
      };
    });
    const handoffsRead = section === "agents" ? (handoffRows ?? []) : [];
    const rows = placeHandoffs(
      posts,
      entryPosition,
      handoffsRead,
      threads.boundary,
      (handoff): IssueHandoffEntry => ({ row: { handoff, kind: "handoff" } })
    );
    return {
      next: threads.next,
      rows,
      unreached: threads.unreached + handoffsRead.length - (rows.length - posts.length),
    };
  }, [
    askRows,
    eventPage,
    handoffRows,
    handoffsFirstRead,
    issue,
    lastRead,
    markRows,
    section,
    streams,
    viewer,
    waiting,
    waitingLost,
  ]);
  const closedRootKey = closedRoots.join(" ");
  const next = merged?.next ?? [];
  const pageReads = streamReads.map(({ error, fetchStatus, isFetchingNextPage, isPaused }) =>
    nextPageRead({ error: error as Error | null, fetchStatus, isFetchingNextPage, isPaused })
  );
  const pageOut = pageReads.some(readOut);
  const moreFailed = !pageOut && reads.some((read) => read.isFetchNextPageError);
  const lost = reads.filter(lostRead).length + (handoffsLost ? 1 : 0);
  const readKeys = new Map<PostRead, QueryKey>([
    [comments, commentRead.queryKey],
    [messages, messageRead.queryKey],
    [asks, askRead.queryKey],
  ]);
  const firstPageLost = (read: PostRead) => {
    const queryKey = readKeys.get(read);
    return read.isRefetchError || (queryKey !== undefined && lostFirstPages.has(hashKey(queryKey)));
  };
  const stale =
    reads.some(firstPageLost) ||
    (section === "agents" && handoffs.isRefetchError) ||
    (section === "waiting" && (replies.isRefetchError || inbox.isRefetchError));
  const retry = useFailedReads(
    [
      ...reads.map((query) => ({ query, queryKey: readKeys.get(query) ?? [] })),
      ...(section === "agents" ? [{ query: handoffs, queryKey: handoffsQuery(key).queryKey }] : []),
      ...(section === "waiting"
        ? [
            { query: replies, queryKey: repliesRead.queryKey },
            { query: inbox, queryKey: inboxQuery().queryKey },
          ]
        : []),
      ...askRootReads.map((query, at) => ({ query, queryKey: askRootQueries[at]?.queryKey ?? [] })),
      ...commentRootReads.map((query, at) => ({
        query,
        queryKey: commentRootQueries[at]?.queryKey ?? [],
      })),
    ],
    lostFirstPages
  );
  const asked = reads.length + (section === "agents" ? 1 : 0);
  const failed = section === "waiting" ? waitingLost : lost > 0 && lost === asked;
  const fetchNext = () => {
    for (const index of next) void streamReads[index]?.fetchNextPage({ cancelRefetch: false });
  };
  const reach =
    merged === undefined || section === "waiting" || reads.some(lostRead)
      ? undefined
      : streamReads.reduce<string | null>((latest, read) => {
          const before = read.hasNextPage ? (read.data?.pages.at(-1)?.before ?? null) : null;
          return before !== null && (latest === null || comparePositions(before, latest) > 0)
            ? before
            : latest;
        }, null);
  const view = `${key} ${section} ${mine ?? ""}`;
  const busy = pageOut || moreFailed || reads.some((read) => read.isFetching);
  const holding = useRefill(view, reach, busy, fetchNext);
  const listsEveryUnread =
    section === "waiting" &&
    replies.data !== undefined &&
    (replies.data.rows?.length ?? 0) >= replies.data.total;
  const [ask, comment, message, handoff, unread, blocked] = useReadStates([
    askRead.queryKey,
    commentRead.queryKey,
    messageRead.queryKey,
    handoffsQuery(key).queryKey,
    repliesRead.queryKey,
    inboxQuery().queryKey,
  ]).map(({ kind }) => kind === "refused");
  const waitingRefused = unread || blocked;
  const refusedKinds = kindsOf(
    section === "waiting"
      ? { ask: waitingRefused, comment: waitingRefused, message: waitingRefused }
      : { ask, comment, handoff, message }
  );
  const steady = useSteadyEntries(
    merged?.rows,
    holding,
    view,
    open,
    handoffsWaiting || handoffsLost ? undefined : handoffRows,
    listsEveryUnread,
    refusedKinds
  );
  const paged = usePagedEntries(view, steady, merged !== undefined, next.length > 0, {
    busy,
    failed: moreFailed,
    fetchNext,
  });
  const loadingMore = pageOut || (paged.wanting && !moreFailed);
  const olderUnread = streamReads.some((read) => read.hasNextPage);
  const drawnLeft = steady.length - paged.rows.length + (merged?.unreached ?? 0);
  const closed = useSteadyClosed(commentSources, closedRootKey, holding, open);
  return {
    closed,
    detailFailed: rootReads.some(lostRead),
    error: failed,
    left: olderUnread ? undefined : drawnLeft,
    listed,
    loadingMore,
    refusedKinds,
    moreFailed,
    more: olderUnread || drawnLeft > 0 ? paged.showMore : undefined,
    moreReads: [...pageReads, ownRead(loadingMore)],
    partFailed: !failed && lost > 0,
    refreshFailed: !failed && lost === 0 && stale,
    handoffsWaiting,
    pending: merged === undefined && !failed,
    retry,
    openUnlisted:
      merged !== undefined &&
      !merged.rows.some((entry) => entryRecord(entry) === open) &&
      steady.some((entry) => entryRecord(entry) === open),
    rows: paged.rows,
    settled: !reads.some((read) => readFailed(read) || read.isFetching || firstPageLost(read)),
    waiting: waiting?.length,
  };
}

interface KeyedRead {
  readonly query: Parameters<typeof readFailed>[0] &
    Parameters<typeof usePageReads>[1][number] & { readonly isFetchingNextPage?: boolean };
  readonly queryKey: QueryKey;
}

function useFailedReads(
  retriable: readonly KeyedRead[],
  lostFirstPages: ReadonlyMap<string, Error>
): PageReadRetry {
  const failing = retriable.filter(
    ({ query, queryKey }) => readFailed(query) || lostFirstPages.has(hashKey(queryKey))
  );
  const reads = usePageReads(
    failing.map(({ queryKey }) => queryKey),
    failing.map(({ query }) => query)
  );
  return {
    onRetry: () => {
      for (const read of reads) void read.refetch();
    },
    reads: reads.map((read, at) => ({
      ...read,
      ended: { error: lostFirstPages.get(read.hash) ?? read.ended.error },
      fetchStatus: failing[at]?.query.isFetchingNextPage === true ? "idle" : read.fetchStatus,
    })),
  };
}

const NO_HASHES: ReadonlyMap<string, Error> = new Map();

function useLostFirstPages(): ReadonlyMap<string, Error> {
  const client = useQueryClient();
  const [lost, setLost] = useState(NO_HASHES);
  useEffect(
    () =>
      client.getQueryCache().subscribe((event) => {
        if (event.type !== "updated") return;
        const { action, query } = event;
        if (!query.queryKey.includes(TAB_READ)) return;
        const hash = query.queryHash;
        if (query.state.fetchMeta?.fetchMore !== undefined) {
          if (action.type === "success" && lost.has(hash)) query.invalidate();
          return;
        }
        if (action.type === "error" && query.state.data !== undefined) {
          setLost((was) =>
            was.get(hash) === action.error ? was : new Map(was).set(hash, action.error)
          );
        } else if (action.type === "success" && action.manual !== true) {
          setLost((was) =>
            was.has(hash) ? new Map([...was].filter(([each]) => each !== hash)) : was
          );
        }
      }),
    [client, lost]
  );
  return lost;
}

const NO_ENTRIES: readonly IssueThreadsEntry[] = [];

function unanswered(read: { readonly data: unknown; readonly errorUpdateCount: number }): boolean {
  return read.data === undefined && read.errorUpdateCount === 0;
}

function lostRead(read: { readonly data: unknown; readonly errorUpdateCount: number }): boolean {
  return read.data === undefined && read.errorUpdateCount > 0;
}

function kindsOf(refused: Readonly<Record<string, boolean | undefined>>): string {
  return Object.keys(refused)
    .filter((kind) => refused[kind])
    .join();
}

export function rowOfRefusedList(row: ThreadsRow, refusedKinds: string): boolean {
  return refusedKinds.split(",").includes(row.kind === "thread" ? row.thread.kind : row.kind);
}

interface Cut {
  readonly at: string | null | undefined;
  readonly pressed: boolean;
  readonly view: string;
  readonly want: number | undefined;
}

function firstCut(view: string): Cut {
  return { at: undefined, pressed: false, view, want: ISSUE_THREADS_PAGE };
}

function cutAt(
  rows: readonly IssueThreadsEntry[],
  want: number,
  more: boolean
): string | null | undefined {
  const last = rows[Math.min(want, rows.length) - 1];
  if (rows.length < want && !more) return null;
  return last === undefined ? undefined : entryPosition(last);
}

function usePagedEntries(
  view: string,
  rows: readonly IssueThreadsEntry[],
  ready: boolean,
  more: boolean,
  reading: { readonly busy: boolean; readonly failed: boolean; readonly fetchNext: () => void }
): {
  readonly rows: readonly IssueThreadsEntry[];
  readonly showMore: () => void;
  readonly wanting: boolean;
} {
  const [cut, setCut] = useState<Cut>(() => firstCut(view));
  const held = cut.view === view ? cut : firstCut(view);
  const { pressed, want } = held;
  const short = want !== undefined && rows.length < want && more;
  const at =
    want === undefined
      ? held.at
      : ready && !(short && pressed)
        ? cutAt(rows, want, more)
        : undefined;
  const settled = want === undefined || at !== undefined;
  const drawn = useMemo(
    () =>
      at === null || at === undefined
        ? rows
        : rows.filter((entry) => comparePositions(entryPosition(entry), at) >= 0),
    [at, rows]
  );
  useEffect(() => {
    if (want === undefined) return;
    if (at !== undefined) {
      setCut({ at, pressed: false, view, want: undefined });
      return;
    }
    if (pressed && short && !reading.busy && !reading.failed) reading.fetchNext();
  });
  return {
    rows: drawn,
    showMore: () => {
      const wanted = drawn.length + ISSUE_THREADS_PAGE;
      setCut({ at: held.at, pressed: true, view, want: wanted });
      if (rows.length < wanted && more) reading.fetchNext();
    },
    wanting: pressed && !settled,
  };
}

function readEntry(entry: IssueThreadsEntry): IssueThreadsEntry {
  if (isHandoffEntry(entry)) return entry;
  const { row, thread } = entry;
  const listedUnread = row.kind === "thread" && row.thread.unread;
  if (!thread.unread && !listedUnread && entry.unread === undefined) return entry;
  const { unread: _mark, ...rest } = entry;
  return {
    ...rest,
    row:
      row.kind === "thread"
        ? { ...row, thread: { ...row.thread, unread: false, unread_count: 0 } }
        : row,
    thread: { ...thread, unread: false, unread_count: 0 },
  };
}

function steadyId(entry: IssueThreadsEntry): string {
  return `${entry.row.kind} ${entryRecord(entry)}`;
}

function useSteadyEntries(
  rows: readonly IssueThreadsEntry[] | undefined,
  holding: boolean,
  view: string,
  open: string | undefined,
  handoffs: readonly HandoffSummary[] | undefined,
  listsEveryUnread: boolean,
  refusedKinds: string
): readonly IssueThreadsEntry[] {
  const held = useRef(new Map<string, IssueThreadsEntry>());
  const drawn = useRef<{ readonly entries: readonly IssueThreadsEntry[]; readonly view: string }>({
    entries: NO_ENTRIES,
    view,
  });
  return useMemo(() => {
    if (rows === undefined) {
      drawn.current = { entries: NO_ENTRIES, view };
      return NO_ENTRIES;
    }
    const kept = new Map<string, IssueThreadsEntry>();
    const steady = rows.map((entry) => {
      const id = steadyId(entry);
      const same = replaceEqualDeep(held.current.get(id), entry);
      kept.set(id, same);
      return same;
    });
    const was = drawn.current.view === view ? drawn.current.entries : NO_ENTRIES;
    for (const [index, entry] of was.entries()) {
      const id = steadyId(entry);
      if (kept.has(id) || (!holding && entryRecord(entry) !== open)) continue;
      if (isHandoffEntry(entry)) {
        const { id: handoff } = entry.row.handoff;
        if (handoffs?.some((read) => read.id === handoff) !== true) continue;
      } else if (rowOfRefusedList(entry.row, refusedKinds)) continue;
      const shown = listsEveryUnread && entryRecord(entry) === open ? readEntry(entry) : entry;
      kept.set(id, shown);
      const ids = steady.map(steadyId);
      let at = -1;
      for (let before = index - 1; before >= 0 && at === -1; before -= 1) {
        const above = was[before];
        at = above === undefined ? -1 : ids.indexOf(steadyId(above));
      }
      steady.splice(at + 1, 0, shown);
    }
    held.current = kept;
    drawn.current = { entries: steady, view };
    return steady;
  }, [handoffs, holding, listsEveryUnread, refusedKinds, open, rows, view]);
}

function useSteadyClosed(
  sources: readonly IssueThreadSource[] | undefined,
  roots: string,
  holding: boolean,
  open: string | undefined
): ReadonlySet<string> {
  const was = useRef<ReadonlySet<string>>(new Set());
  return useMemo(() => {
    const listed = new Set(
      (sources ?? []).flatMap((source) =>
        source.kind === "comment" ? [source.row.comment.id] : []
      )
    );
    const closed = new Set([...closedComments(sources ?? []), ...roots.split(" ").filter(Boolean)]);
    for (const id of was.current) {
      if (!listed.has(id) && (holding || id === open)) closed.add(id);
    }
    was.current = closed;
    return closed;
  }, [holding, open, roots, sources]);
}

function useRefill(
  view: string,
  reach: string | null | undefined,
  busy: boolean,
  fetchNext: () => void
): boolean {
  const reached = useRef<{ readonly at: string | null; readonly view: string } | undefined>(
    undefined
  );
  const pushedPast = (held: { readonly at: string | null } | undefined) =>
    held !== undefined &&
    reach !== undefined &&
    reach !== null &&
    (held.at === null || comparePositions(reach, held.at) > 0);
  useEffect(() => {
    if (reach === undefined) return;
    const held = reached.current?.view === view ? reached.current : undefined;
    const older =
      held !== undefined &&
      held.at !== null &&
      (reach === null || comparePositions(reach, held.at) < 0);
    if (held === undefined || older) {
      reached.current = { at: reach, view };
      return;
    }
    if (pushedPast(held) && !busy) readingAs(backgroundRead(), fetchNext);
  });
  return pushedPast(reached.current?.view === view ? reached.current : undefined);
}

function newestAt(turns: readonly { readonly created_at: string }[]): string | undefined {
  return turns.reduce<string | undefined>(
    (latest, turn) =>
      latest === undefined || compareTimestamps(turn.created_at, latest) > 0
        ? turn.created_at
        : latest,
    undefined
  );
}

export type IssueThreadOpening =
  | { readonly kind: "elsewhere"; readonly issueKey: string; readonly thread: string }
  | { readonly kind: "failed" }
  | { readonly kind: "handoff"; readonly handoff: HandoffHead }
  | { readonly kind: "held"; readonly thread: string }
  | { readonly kind: "missing" }
  | { readonly kind: "opening" }
  | { readonly facts: InboxListRow; readonly kind: "row"; readonly row: MyReplyRow };

function placed(
  issue: IssueOfThreads,
  found: { readonly id: string; readonly issueKey: string | null; readonly thread: string },
  row: () => MyReplyRow,
  facts?: InboxListRow
): IssueThreadOpening {
  if (found.issueKey === null) return { kind: "missing" };
  if (found.issueKey !== issue.key) {
    return { issueKey: found.issueKey, kind: "elsewhere", thread: found.thread };
  }
  if (found.thread !== found.id) return { kind: "held", thread: found.thread };
  const opened = row();
  return { facts: facts ?? { kind: "thread", thread: opened }, kind: "row", row: opened };
}

const openingQueries = (issueKey: string, id: string | undefined) =>
  [askQuery(id), commentQuery(id), messageQuery(issueKey, id), handoffQuery(id ?? "")] as const;

export const openingHashes = (issueKey: string, id: string | undefined): readonly string[] =>
  openingQueries(issueKey, id).map(({ queryKey }) => hashKey(queryKey));

export function useIssueThread(
  issue: IssueOfThreads,
  id: string | undefined,
  listed: IssueThreadsEntry | undefined
): IssueThreadOpening | undefined {
  const look = id !== undefined && listed === undefined;
  const [ask, comment, message, handoff] = openingQueries(issue.key, id);
  const reads = useQueries({
    queries: [
      { ...ask, enabled: look, retry: false },
      { ...comment, enabled: look, retry: false },
      { ...message, enabled: look, retry: false },
      { ...handoff, enabled: look, retry: false },
    ],
  });
  const refused = useReadState(handoff.queryKey).kind === "refused";
  const opening = threadOpening(issue, id, listed, reads, refused);
  const [shown, setShown] = useState<HandoffHead | undefined>(undefined);
  const holds = opening?.kind === "opening" && shown?.id === id && !reads[3].isError;
  const kept = opening?.kind === "handoff" ? opening.handoff : holds ? shown : undefined;
  if (kept?.id !== shown?.id) setShown(kept === undefined ? undefined : unsigned(kept));
  return holds && shown !== undefined ? { handoff: shown, kind: "handoff" } : opening;
}

function unsigned({ created_at, id, issue_key, phase, version }: HandoffHead): HandoffHead {
  return { created_at, id, issue_key, phase, version };
}

type ThreadReads = readonly [
  UseQueryResult<AskRead>,
  UseQueryResult<CommentRead>,
  UseQueryResult<MessageRead>,
  UseQueryResult<Handoff>,
];

function threadOpening(
  issue: IssueOfThreads,
  id: string | undefined,
  listed: IssueThreadsEntry | undefined,
  [ask, comment, message, handoff]: ThreadReads,
  handoffRefused: boolean
): IssueThreadOpening | undefined {
  if (id === undefined) return undefined;
  if (listed !== undefined) {
    if (!isHandoffEntry(listed)) {
      return { facts: listed.facts ?? listed.row, kind: "row", row: listed.thread };
    }
    const { handoff: head } = listed.row;
    return {
      handoff: handoffRefused ? unsigned(head) : head,
      kind: "handoff",
    };
  }
  if (handoff.data !== undefined && !handoffRefused) {
    return handoff.data.issue_key === issue.key
      ? { handoff: handoff.data, kind: "handoff" }
      : { issueKey: handoff.data.issue_key, kind: "elsewhere", thread: id };
  }
  if (comment.data !== undefined) {
    const { comment: root, replies } = comment.data;
    return placed(
      issue,
      { id, issueKey: root.issue_key, thread: root.ask_id ?? root.reply_to ?? root.id },
      () =>
        issueThreadRow(issue, {
          kind: "comment",
          row: {
            comment: root,
            last_activity_at: newestAt([root, ...(replies ?? [])]) ?? root.created_at,
            replies,
          },
        })
    );
  }
  if (message.data !== undefined) {
    const { message: root, replies } = message.data;
    return placed(
      issue,
      { id, issueKey: root.issue_key, thread: root.in_reply_to ?? root.id },
      () =>
        issueThreadRow(issue, {
          kind: "message",
          row: {
            last_activity_at: newestAt([root, ...(replies ?? [])]) ?? root.created_at,
            message: root,
            replies,
          },
        })
    );
  }
  if (ask.data !== undefined) {
    const { ask: root, ...thread } = ask.data;
    const at = newestAt([root, ...(thread.replies ?? [])]) ?? root.created_at;
    return placed(
      issue,
      { id, issueKey: root.issue_key, thread: root.id },
      () => issueThreadRow(issue, { kind: "ask", row: { ...root, last_activity_at: at, thread } }),
      { ask: askReadRow(issue, ask.data, at), kind: "ask" }
    );
  }
  const reads = [ask, comment, message, handoff];
  if (reads.some((read) => !read.isError)) return { kind: "opening" };
  return reads.every((read) => isMissingOrForbidden(read.error))
    ? { kind: "missing" }
    : { kind: "failed" };
}
