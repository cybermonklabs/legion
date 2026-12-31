import {
  hashKey,
  infiniteQueryOptions,
  type QueryKey,
  replaceEqualDeep,
  useInfiniteQuery,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";

import { ApiError, api } from "../../api/client";
import { issueThreadListKey } from "../../api/other-reads";
import { readFailed, readState, usePageReads, useRefusedReads } from "../../api/page-error";
import {
  handoffQuery,
  handoffsQuery,
  inboxQuery,
  myRepliesOwnerQuery,
  userStateQuery,
} from "../../api/queries";
import {
  failedRead,
  pageRetry,
  readAnswerOrder,
  threadListRefusalOrder,
} from "../../api/query-client";
import type { HandoffSummary, InboxRow, MyReplyRow } from "../../api/types";
import { type ButtonRead, nextPageRead, ownRead, readOut } from "../../components/read-button";
import { issueProject } from "../../lib/issue-key";
import { compareTimestamps } from "../../lib/timestamps";
import { isClosedComment } from "../conversation/conversation-model";
import { dashboardRepliesQuery, isDaemon } from "../dashboard/unread-replies";
import {
  type InboxListRow,
  inboxRowReadKeys,
  type RefusedReads,
  rowLastActivityAt,
} from "../inbox/list-row";
import type { ReadRetry } from "../inbox/useInboxThreadRows";
import { stateForIssue } from "../issue/pins";
import { askQuery, commentQuery, EVENT_FRESH, messageQuery } from "../refs/reference-target";
import { type HandoffRow, handoffPosition, placeHandoffs } from "./handoff-rows";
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
} from "./issue-thread-rows";
import { threadEventsQuery } from "./thread-events";
import { useThreadItemRecovery } from "./thread-item-recovery";
import type { ThreadsSection } from "./threads-view";
import { waitingAsks, waitingRows } from "./waiting";

export const ISSUE_THREADS_PAGE = 20;

const TAB_READ = "issue-threads";

interface MessageNarrowing {
  readonly author?: string;
  readonly person: "in" | "none";
}

export const issueCommentThreadsQuery = (key: string, author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: [
      ...issueThreadListKey("comments", key),
      TAB_READ,
      { author: author ?? null, person: "in" },
    ],
    queryFn: ({ pageParam }) =>
      api.listCommentThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: ISSUE_THREADS_PAGE,
        person: "in",
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export const issueMessageThreadsQuery = (key: string, narrowing: MessageNarrowing) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: [
      ...issueThreadListKey("issue-messages", key),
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
    queryKey: [...issueThreadListKey("asks", key), TAB_READ, { author: author ?? null }],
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

export interface IssueThreadEntry {
  readonly facts?: InboxListRow;
  readonly position?: string;
  readonly queryKeys: readonly QueryKey[];
  readonly row: InboxListRow;
  readonly thread: MyReplyRow;
  readonly unread?: boolean;
}

export interface IssueHandoffEntry {
  readonly facts?: undefined;
  readonly queryKeys: readonly QueryKey[];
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

export interface IssueThreadList {
  readonly closed: ReadonlySet<string>;
  readonly detailFailed: boolean;
  readonly partFailed: boolean;
  readonly error: boolean;
  readonly left: number | undefined;
  readonly loadingMore: boolean;
  readonly moreFailed: boolean;
  readonly more: (() => void) | undefined;
  readonly moreReads: readonly ButtonRead[];
  readonly pending: boolean;
  readonly refreshFailed: boolean;
  readonly retry: ReadRetry;
  readonly rows: readonly IssueThreadsEntry[];
  readonly settled: boolean;
  readonly waiting: number | undefined;
}

function entryRefused(entry: IssueThreadsEntry, refused: RefusedReads): boolean {
  const itemKeys = isHandoffEntry(entry)
    ? [handoffQuery(entry.row.handoff.id).queryKey]
    : inboxRowReadKeys(entry.row, { includeApprovalDocument: false });
  return refused([...entry.queryKeys, ...itemKeys]);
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
      return {
        queryKeys: [inboxQuery().queryKey],
        row,
        thread: inboxAskThread(issue, ask, rowLastActivityAt(row)),
      };
    }),
    ...waitingRows(replies, issue.key)
      .filter((thread) => !askIds.has(thread.thread_id))
      .map((thread): IssueThreadEntry => {
        const ask = askRoots.get(thread.thread_id);
        return {
          ...(ask === undefined ? {} : { facts: { ask, kind: "ask" } }),
          queryKeys: [dashboardRepliesQuery(issue.key).queryKey],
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
  const refused = useRefusedReads();
  const project = issueProject(key);
  const mine = section === "mine" ? viewer : undefined;
  const posts = section === "all" || mine !== undefined;
  const person = section === "agents" ? "none" : "in";
  const commentsQuery = useMemo(() => issueCommentThreadsQuery(key, mine), [key, mine]);
  const messagesQuery = useMemo(
    () => issueMessageThreadsQuery(key, { author: mine, person }),
    [key, mine, person]
  );
  const asksQuery = useMemo(() => issueAskThreadsQuery(key, mine), [key, mine]);
  useThreadItemRecovery(key, [
    ...(posts ? [commentsQuery.queryKey, asksQuery.queryKey] : []),
    ...(posts || section === "agents" ? [messagesQuery.queryKey] : []),
  ]);
  const repliesQuery = dashboardRepliesQuery(key);
  const handoffsListQuery = useMemo(() => handoffsQuery(key), [key]);
  const marksQuery = useMemo(() => myRepliesOwnerQuery({ issue: key }), [key]);
  const comments = useInfiniteQuery({ ...commentsQuery, enabled: posts });
  const messages = useInfiniteQuery({ ...messagesQuery, enabled: posts || section === "agents" });
  const asks = useInfiniteQuery({ ...asksQuery, enabled: posts });
  const lostFirstPages = useLostFirstPages();
  const handoffs = useQuery({ ...handoffsListQuery, enabled: section === "agents" });
  const marks = useQuery({ ...marksQuery, ...EVENT_FRESH });
  const replies = useQuery({ ...repliesQuery, ...EVENT_FRESH });
  const inbox = useQuery(inboxQuery());
  const replyRows = refused([repliesQuery.queryKey]) ? null : replies.data?.rows;
  const inboxRows = refused([inboxQuery().queryKey]) ? [] : inbox.data;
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
  const askRoots = useMemo(() => {
    const at = new Map(rootThreads.map((thread) => [thread.thread_id, thread.reply.created_at]));
    return new Map(
      askRootReads.flatMap((read) =>
        read.data === undefined || refused([askQuery(read.data.ask.id).queryKey])
          ? []
          : [
              [
                read.data.ask.id,
                askReadRow(issue, read.data, at.get(read.data.ask.id) ?? read.data.ask.created_at),
              ] as const,
            ]
      )
    );
  }, [askRootReads, issue, refused, rootThreads]);
  const closedRoots = commentRootReads.flatMap((read) =>
    read.data !== undefined &&
    !refused([commentQuery(read.data.comment.id).queryKey]) &&
    isClosedComment(read.data.comment)
      ? [read.data.comment.id]
      : []
  );
  type PostRead = typeof comments | typeof messages | typeof asks;
  type PostReadName = "asks" | "comments" | "messages";
  const commentsRefused = refused([commentsQuery.queryKey]);
  const messagesRefused = refused([messagesQuery.queryKey]);
  const asksRefused = refused([asksQuery.queryKey]);
  const handoffsRefused = refused([handoffsListQuery.queryKey]);
  const messageRead = { query: messages, queryKey: messagesQuery.queryKey };
  const posted: readonly KeyedRead<PostRead>[] =
    section === "waiting"
      ? []
      : section === "agents"
        ? [messageRead]
        : [
            { query: comments, queryKey: commentsQuery.queryKey },
            messageRead,
            { query: asks, queryKey: asksQuery.queryKey },
          ];
  const reads = posted.map(({ query }) => query);
  const detailReads = [
    ...askRootReads.map((query, at) => ({ query, queryKey: askRootQueries[at]?.queryKey ?? [] })),
    ...commentRootReads.map((query, at) => ({
      query,
      queryKey: commentRootQueries[at]?.queryKey ?? [],
    })),
  ];
  const commentSources = useMemo(
    (): IssueThreadSource[] | undefined =>
      commentsRefused
        ? undefined
        : comments.data?.pages.flatMap((page) =>
            (page.threads ?? [])
              .filter((row) => !isDaemon(row.comment.author, project))
              .map((row): IssueThreadSource => ({ kind: "comment", row }))
          ),
    [comments.data, commentsRefused, project]
  );
  const waitingOn = posted.some(({ query, queryKey }) => !refused([queryKey]) && unanswered(query));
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
    if (section !== "agents" && commentSources !== undefined) {
      drawn.push({
        from: "comments",
        stream: {
          more: comments.hasNextPage,
          queryKey: commentsQuery.queryKey,
          reach: comments.data?.pages.at(-1)?.before ?? undefined,
          sources: commentSources,
        },
      });
    }
    if (!messagesRefused && messages.data !== undefined) {
      drawn.push({
        from: "messages",
        stream: {
          more: messages.hasNextPage,
          queryKey: messagesQuery.queryKey,
          reach: messages.data.pages.at(-1)?.before ?? undefined,
          sources: messages.data.pages.flatMap((page) =>
            (page.threads ?? []).map((row): IssueThreadSource => ({ kind: "message", row }))
          ),
        },
      });
    }
    if (!asksRefused && section !== "agents" && asks.data !== undefined) {
      drawn.push({
        from: "asks",
        stream: {
          more: asks.hasNextPage,
          queryKey: asksQuery.queryKey,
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
    asksQuery.queryKey,
    asksRefused,
    commentSources,
    comments.data,
    comments.hasNextPage,
    commentsQuery.queryKey,
    messages.data,
    messages.hasNextPage,
    messagesQuery.queryKey,
    messagesRefused,
    mine,
    section,
    waitingOn,
  ]);
  const postReads: Record<PostReadName, PostRead> = { asks, comments, messages };
  const streamReads = (streamed?.from ?? []).map((name) => postReads[name]);
  const marksRefused = refused([marksQuery.queryKey]);
  const markRows = Array.isArray(marks.data) || marksRefused ? undefined : marks.data?.rows;
  const askRows = useMemo(
    () =>
      new Map(
        section === "waiting" || section === "agents" || asksRefused
          ? []
          : (asks.data?.pages ?? [])
              .flatMap((page) => page.threads ?? [])
              .map((ask) => [ask.id, issueAskRow(issue, ask)] as const)
      ),
    [asks.data, asksRefused, issue, section]
  );
  const waiting = useMemo(
    () =>
      replyRows === undefined || inboxRows === undefined
        ? undefined
        : waitingEntries(issue, replyRows, inboxRows, viewer, askRoots),
    [askRoots, inboxRows, issue, replyRows, viewer]
  );
  const handoffRows = handoffsRefused ? undefined : handoffs.data;
  const eventsQuery = threadEventsQuery(key);
  const events = useInfiniteQuery({ ...eventsQuery, enabled: section !== "waiting" });
  const repliesWhole =
    !marksRefused &&
    marks.data !== undefined &&
    !Array.isArray(marks.data) &&
    marks.data.total <= (marks.data.rows ?? []).length;
  const eventPage =
    repliesWhole && !refused([eventsQuery.queryKey]) ? events.data?.pages[0] : undefined;
  const readStateQuery = userStateQuery();
  const issueState = useQuery(readStateQuery).data;
  const lastRead =
    issueState === undefined || refused([readStateQuery.queryKey])
      ? undefined
      : stateForIssue(issueState, key).last_read_seq;
  const handoffsLost = section === "agents" && (handoffsRefused || lostRead(handoffs));
  const handoffsWaiting = section === "agents" && !handoffsRefused && unanswered(handoffs);
  const streams = streamed?.streams;
  const merged = useMemo(():
    | {
        readonly next: readonly number[];
        readonly rows: readonly IssueThreadsEntry[];
        readonly unreached: number;
      }
    | undefined => {
    if (section === "waiting") {
      return waiting === undefined ? undefined : { next: [], rows: waiting, unreached: 0 };
    }
    if (streams === undefined || handoffsWaiting) return undefined;
    const unread = new Map((markRows ?? []).map((row) => [row.thread_id, row]));
    const threads = mergeIssueThreads(issue, streams, unread);
    const marked = issueEventMarks(streams, eventPage, lastRead, viewer);
    const posts = threads.rows.map(({ position, queryKey, thread }): IssueThreadEntry => {
      const count = unread.has(thread.thread_id) ? 0 : (marked.get(thread.thread_id) ?? 0);
      const listed = count === 0 ? thread : { ...thread, unread: true, unread_count: count };
      const ask = askRows.get(thread.thread_id);
      return {
        position,
        queryKeys:
          unread.get(thread.thread_id) === thread ? [queryKey, marksQuery.queryKey] : [queryKey],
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
      (handoff): IssueHandoffEntry => ({
        queryKeys: [handoffsListQuery.queryKey],
        row: { handoff, kind: "handoff" },
      })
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
    handoffsListQuery.queryKey,
    handoffsWaiting,
    issue,
    lastRead,
    markRows,
    marksQuery.queryKey,
    section,
    streams,
    viewer,
    waiting,
  ]);
  const closedRootKey = closedRoots.join(" ");
  const next = merged?.next ?? [];
  const pageReads = streamReads.map(({ error, fetchStatus, isFetchingNextPage, isPaused }) =>
    nextPageRead({ error: error as Error | null, fetchStatus, isFetchingNextPage, isPaused })
  );
  const pageOut = pageReads.some(readOut);
  const moreFailed = !pageOut && streamReads.some((read) => read.isFetchNextPageError);
  const lostSource = ({ query, queryKey }: KeyedRead) => lostRead(query) || refused([queryKey]);
  const firstPageLost = ({ query, queryKey }: KeyedRead<PostRead>) =>
    query.isRefetchError || lostFirstPages.has(hashKey(queryKey));
  const lost = posted.filter(lostSource).length + (handoffsLost ? 1 : 0);
  const stale =
    posted.some(firstPageLost) ||
    (section === "agents" && handoffs.isRefetchError) ||
    (section === "waiting" && (replies.isRefetchError || inbox.isRefetchError));
  const retry = useFailedReads(
    [
      ...posted,
      ...(section === "agents" ? [{ query: handoffs, queryKey: handoffsListQuery.queryKey }] : []),
      ...(section === "waiting"
        ? [
            { query: replies, queryKey: repliesQuery.queryKey },
            { query: inbox, queryKey: inboxQuery().queryKey },
          ]
        : []),
      ...detailReads,
    ],
    lostFirstPages
  );
  const asked = reads.length + (section === "agents" ? 1 : 0);
  const failed =
    section === "waiting" ? [replies, inbox].some(lostRead) : lost > 0 && lost === asked;
  const fetchNext = () => {
    for (const index of next) void streamReads[index]?.fetchNextPage({ cancelRefetch: false });
  };
  const reach =
    merged === undefined || section === "waiting" || posted.some(lostSource)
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
  const steady = useSteadyEntries(merged?.rows, holding, view, open, refused);
  const paged = usePagedEntries(view, steady, merged !== undefined, next.length > 0, {
    busy,
    failed: moreFailed,
    fetchNext,
  });
  const loadingMore = pageOut || (paged.wanting && !moreFailed);
  const olderUnread = streamReads.some((read) => read.hasNextPage);
  const drawnLeft = steady.length - paged.rows.length + (merged?.unreached ?? 0);
  const closed = useSteadyClosed(
    commentSources,
    closedRootKey,
    holding && !commentsRefused,
    commentsRefused ? undefined : open
  );
  return {
    closed,
    detailFailed: detailReads.some(lostSource),
    error: failed,
    left: olderUnread ? undefined : drawnLeft,
    loadingMore,
    moreFailed,
    more: olderUnread || drawnLeft > 0 ? paged.showMore : undefined,
    moreReads: [...pageReads, ownRead(loadingMore)],
    partFailed: !failed && lost > 0,
    refreshFailed: !failed && lost === 0 && stale,
    pending: merged === undefined && !failed,
    retry,
    rows: paged.rows,
    settled: !posted.some(
      (read) =>
        lostSource(read) || readFailed(read.query) || read.query.isFetching || firstPageLost(read)
    ),
    waiting: waiting?.length,
  };
}

type RetryQuery = Parameters<typeof readFailed>[0] &
  Parameters<typeof usePageReads>[1][number] & { readonly isFetchingNextPage?: boolean };

interface KeyedRead<Q extends RetryQuery = RetryQuery> {
  readonly query: Q;
  readonly queryKey: QueryKey;
}

function useFailedReads(
  retriable: readonly KeyedRead[],
  lostFirstPages: ReadonlySet<string>
): ReadRetry {
  const all = usePageReads(
    retriable.map(({ queryKey }) => queryKey),
    retriable.map(({ query }) => query)
  );
  const reads = all.flatMap((read, at) => {
    const source = retriable[at];
    if (
      source === undefined ||
      (read.error == null && !readFailed(source.query) && !lostFirstPages.has(read.hash))
    ) {
      return [];
    }
    if (source.query.isFetchingNextPage === true)
      return [{ ...read, fetchStatus: "idle" as const }];
    return [read];
  });
  return {
    onRetry: () => {
      for (const read of reads) void read.refetch();
    },
    reads,
  };
}

const NO_HASHES: ReadonlySet<string> = new Set();

function useLostFirstPages(): ReadonlySet<string> {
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
          setLost((was) => (was.has(hash) ? was : new Set([...was, hash])));
        } else if (action.type === "success" && action.manual !== true) {
          setLost((was) =>
            was.has(hash) ? new Set([...was].filter((each) => each !== hash)) : was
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

function useSteadyEntries(
  rows: readonly IssueThreadsEntry[] | undefined,
  holding: boolean,
  view: string,
  open: string | undefined,
  refused: RefusedReads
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
    const steady = rows
      .filter((entry) => !entryRefused(entry, refused))
      .map((entry) => {
        const id = `${entry.row.kind} ${entryRecord(entry)}`;
        const same = replaceEqualDeep(held.current.get(id), entry);
        kept.set(id, same);
        return same;
      });
    const was = drawn.current.view === view ? drawn.current.entries : NO_ENTRIES;
    for (const entry of was) {
      const record = entryRecord(entry);
      const id = `${entry.row.kind} ${record}`;
      if (kept.has(id) || (!holding && record !== open) || entryRefused(entry, refused)) continue;
      kept.set(id, entry);
      steady.push(entry);
    }
    held.current = kept;
    drawn.current = { entries: steady, view };
    return steady;
  }, [holding, open, refused, rows, view]);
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
    if (pushedPast(held) && !busy) fetchNext();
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
  | { readonly kind: "handoff"; readonly handoff: HandoffSummary }
  | { readonly kind: "held"; readonly thread: string }
  | { readonly kind: "missing" }
  | { readonly kind: "opening" }
  | { readonly kind: "row"; readonly row: MyReplyRow };

function notFound(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 403 || error.status === 404);
}

function placed(
  issue: IssueOfThreads,
  found: { readonly id: string; readonly issueKey: string | null; readonly thread: string },
  row: () => MyReplyRow
): IssueThreadOpening {
  if (found.issueKey === null) return { kind: "missing" };
  if (found.issueKey !== issue.key) {
    return { issueKey: found.issueKey, kind: "elsewhere", thread: found.thread };
  }
  return found.thread === found.id
    ? { kind: "row", row: row() }
    : { kind: "held", thread: found.thread };
}

export function useIssueThread(
  issue: IssueOfThreads,
  id: string | undefined,
  listed: IssueThreadsEntry | undefined
): IssueThreadOpening | undefined {
  const refused = useRefusedReads();
  const client = useQueryClient();
  const listedRefusalOrder = threadListRefusalOrder(client, issue.key, id);
  const current = listed !== undefined && !entryRefused(listed, refused) ? listed : undefined;
  const previous = useRef<{ readonly issueKey: string; readonly entry: IssueThreadsEntry }>(
    undefined
  );
  const kept =
    previous.current !== undefined &&
    previous.current.issueKey === issue.key &&
    entryRecord(previous.current.entry) === id &&
    !entryRefused(previous.current.entry, refused)
      ? previous.current.entry
      : undefined;
  const listedSource = useRef<{
    readonly id: string;
    readonly issueKey: string;
    readonly queryKeys: readonly QueryKey[];
  }>(undefined);
  const source = listedSource.current;
  const previousSource = source?.id === id && source?.issueKey === issue.key ? source : undefined;
  const refusalOrder = Math.max(
    listedRefusalOrder,
    ...(previousSource?.queryKeys ?? []).map((key) => failedRead(client, key)?.refusalOrder ?? 0)
  );
  const canUseDetail = (key: QueryKey) =>
    !refused([key]) && (refusalOrder === 0 || (readAnswerOrder(client, key) ?? 0) > refusalOrder);
  useLayoutEffect(() => {
    const entry = current ?? kept;
    previous.current = entry === undefined ? undefined : { issueKey: issue.key, entry };
    listedSource.current =
      current === undefined
        ? previousSource
        : { id: entryRecord(current), issueKey: issue.key, queryKeys: current.queryKeys };
  });
  const detail = {
    enabled: id !== undefined && current === undefined,
    retry: false,
    ...(refusalOrder === 0 ? {} : { staleTime: 0 }),
  } as const;
  const askRead = askQuery(id);
  const commentRead = commentQuery(id);
  const messageRead = messageQuery(issue.key, id);
  const handoffRead = handoffQuery(id ?? "");
  const [ask, comment, message, handoff] = useQueries({
    queries: [
      { ...askRead, ...detail },
      { ...commentRead, ...detail },
      { ...messageRead, ...detail },
      { ...handoffRead, ...detail },
    ],
  });
  if (id === undefined) return undefined;
  const entry = current ?? kept;
  const fromList: IssueThreadOpening | undefined =
    entry === undefined
      ? undefined
      : isHandoffEntry(entry)
        ? { handoff: entry.row.handoff, kind: "handoff" }
        : { kind: "row", row: entry.thread };
  if (current !== undefined) return fromList;
  if (canUseDetail(handoffRead.queryKey) && handoff.data !== undefined) {
    return handoff.data.issue_key === issue.key
      ? { handoff: handoff.data, kind: "handoff" }
      : { issueKey: handoff.data.issue_key, kind: "elsewhere", thread: id };
  }
  if (canUseDetail(commentRead.queryKey) && comment.data !== undefined) {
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
  if (canUseDetail(messageRead.queryKey) && message.data !== undefined) {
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
  if (canUseDetail(askRead.queryKey) && ask.data !== undefined) {
    const { ask: root, ...thread } = ask.data;
    return placed(issue, { id, issueKey: root.issue_key, thread: root.id }, () =>
      issueThreadRow(issue, {
        kind: "ask",
        row: {
          ...root,
          last_activity_at: newestAt([root, ...(thread.replies ?? [])]) ?? root.created_at,
          thread,
        },
      })
    );
  }
  if (fromList !== undefined) return fromList;
  const reads = [
    { query: ask, queryKey: askRead.queryKey },
    { query: comment, queryKey: commentRead.queryKey },
    { query: message, queryKey: messageRead.queryKey },
    { query: handoff, queryKey: handoffRead.queryKey },
  ];
  const errors = reads.map(({ query, queryKey }) =>
    refused([queryKey])
      ? readState(client, queryKey).error
      : refusalOrder > 0 && query.fetchStatus !== "idle"
        ? null
        : query.error
  );
  if (errors.some((error) => error == null)) return { kind: "opening" };
  return errors.every(notFound) ? { kind: "missing" } : { kind: "failed" };
}
