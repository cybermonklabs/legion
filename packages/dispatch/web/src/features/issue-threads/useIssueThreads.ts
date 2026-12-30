import {
  infiniteQueryOptions,
  type QueryKey,
  replaceEqualDeep,
  useInfiniteQuery,
  useQueries,
  useQuery,
} from "@tanstack/react-query";
import { useEffect, useMemo, useRef } from "react";

import { ApiError, api } from "../../api/client";
import { readFailed, usePageReads } from "../../api/page-error";
import { handoffQuery, handoffsQuery, inboxQuery, myRepliesOwnerQuery } from "../../api/queries";
import { pageRetry } from "../../api/query-client";
import type { HandoffSummary, InboxRow, MyReplyRow } from "../../api/types";
import { type ButtonRead, nextPageRead, readOut } from "../../components/read-button";
import { issueProject } from "../../lib/issue-key";
import { compareTimestamps } from "../../lib/timestamps";
import { isClosedComment } from "../conversation/conversation-model";
import { dashboardRepliesQuery, isDaemon } from "../dashboard/unread-replies";
import { waitingOnYou } from "../inbox/BlockedOnYou";
import { type InboxListRow, rowLastActivityAt } from "../inbox/list-row";
import type { ReadRetry } from "../inbox/useInboxThreadRows";
import { askQuery, commentQuery, EVENT_FRESH, messageQuery } from "../refs/reference-target";
import { type HandoffRow, placeHandoffs } from "./handoff-rows";
import {
  askReadRow,
  type IssueOfThreads,
  type IssueThreadSource,
  type IssueThreadStream,
  inboxAskThread,
  issueAskRow,
  issueThreadRow,
  mergeIssueThreads,
} from "./issue-thread-rows";
import type { ThreadsSection } from "./threads-view";

export const ISSUE_THREADS_PAGE = 50;

const TAB_READ = "issue-threads";

interface MessageNarrowing {
  readonly author?: string;
  readonly person: "in" | "none";
}

export const issueCommentThreadsQuery = (key: string, author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["comments", key, "threads", TAB_READ, { author: author ?? null, person: "in" }],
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

export interface IssueThreadEntry {
  readonly facts?: InboxListRow;
  readonly row: InboxListRow;
  readonly thread: MyReplyRow;
}

export interface IssueHandoffEntry {
  readonly facts?: undefined;
  readonly row: HandoffRow;
  readonly thread?: undefined;
}

export type IssueThreadsEntry = IssueThreadEntry | IssueHandoffEntry;

export function isHandoffEntry(entry: IssueThreadsEntry): entry is IssueHandoffEntry {
  return entry.row.kind === "handoff";
}

export function entryRecord(entry: IssueThreadsEntry): string {
  return isHandoffEntry(entry) ? entry.row.handoff.id : entry.thread.thread_id;
}

export interface IssueThreadList {
  readonly closed: ReadonlySet<string>;
  readonly detailFailed: boolean;
  readonly detailRetry: ReadRetry;
  readonly error: boolean;
  readonly more: (() => void) | undefined;
  readonly moreFailed: boolean;
  readonly moreReads: readonly ButtonRead[];
  readonly partFailed: boolean;
  readonly pending: boolean;
  readonly retry: ReadRetry;
  readonly rows: readonly IssueThreadsEntry[];
  readonly waiting: number | undefined;
}

type RetriedQuery = Parameters<typeof readFailed>[0] & Parameters<typeof usePageReads>[1][number];

interface KeyedRead<Q extends RetriedQuery = RetriedQuery> {
  readonly query: Q;
  readonly queryKey: QueryKey;
}

function neverRead(query: RetriedQuery): boolean {
  return readFailed(query) && query.data === undefined;
}

function unanswered(query: RetriedQuery): boolean {
  return query.data === undefined && !readFailed(query);
}

function useFailedReads(retriable: readonly KeyedRead[]): ReadRetry {
  const failing = retriable.filter(({ query }) => readFailed(query));
  const reads = usePageReads(
    failing.map(({ queryKey }) => queryKey),
    failing.map(({ query }) => query)
  );
  return {
    onRetry: () => {
      for (const read of reads) void read.refetch();
    },
    reads,
  };
}

export function waitingRows(rows: readonly MyReplyRow[] | null, key: string): MyReplyRow[] {
  const project = issueProject(key);
  return (rows ?? []).filter((row) => row.unread && !isDaemon(row.root_author, project));
}

export function waitingAsks(
  issue: IssueOfThreads,
  asks: readonly InboxRow[],
  viewer: string | undefined
): InboxRow[] {
  return waitingOnYou(
    asks.filter((ask) => ask.issue_key === issue.key),
    viewer
  );
}

export function waitingEntries(
  issue: IssueOfThreads,
  replies: readonly MyReplyRow[] | null,
  asks: readonly InboxRow[],
  viewer: string | undefined,
  askRoots: ReadonlyMap<string, InboxRow> = new Map()
): IssueThreadEntry[] {
  const ours = waitingAsks(issue, asks, viewer);
  const askIds = new Set(ours.map((ask) => ask.id));
  const entries: IssueThreadEntry[] = [
    ...ours.map((ask): IssueThreadEntry => {
      const row: InboxListRow = { ask, kind: "ask" };
      return { row, thread: inboxAskThread(issue, ask, rowLastActivityAt(row)) };
    }),
    ...waitingRows(replies, issue.key)
      .filter((thread) => !askIds.has(thread.thread_id))
      .map((thread): IssueThreadEntry => {
        const ask = askRoots.get(thread.thread_id);
        return {
          ...(ask === undefined ? {} : { facts: { ask, kind: "ask" } }),
          row: { kind: "thread", thread },
          thread,
        };
      }),
  ];
  return entries.sort((a, b) => compareTimestamps(entryAt(b), entryAt(a)));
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
  viewer: string | undefined
): IssueThreadList {
  const { key } = issue;
  const project = issueProject(key);
  const mine = section === "mine" ? viewer : undefined;
  const posts = section === "all" || mine !== undefined;
  const commentsQuery = issueCommentThreadsQuery(key, mine);
  const messagesQuery = issueMessageThreadsQuery(
    key,
    section === "agents" ? { person: "none" } : { author: mine, person: "in" }
  );
  const asksQuery = issueAskThreadsQuery(key, mine);
  const repliesQuery = dashboardRepliesQuery(key);
  const handoffsListQuery = handoffsQuery(key);
  const comments = useInfiniteQuery({ ...commentsQuery, enabled: posts });
  const messages = useInfiniteQuery({ ...messagesQuery, enabled: posts || section === "agents" });
  const asks = useInfiniteQuery({ ...asksQuery, enabled: posts });
  const handoffs = useQuery({ ...handoffsListQuery, enabled: section === "agents" });
  const marks = useQuery({ ...myRepliesOwnerQuery({ issue: key }), ...EVENT_FRESH });
  const replies = useQuery({ ...repliesQuery, ...EVENT_FRESH });
  const inbox = useQuery(inboxQuery());
  const replyRows = replies.data?.rows;
  const inboxRows = inbox.data;
  const rootThreads = useMemo(() => {
    if (section !== "waiting" || inboxRows === undefined) return [];
    const ours = new Set(waitingAsks(issue, inboxRows, viewer).map((ask) => ask.id));
    return waitingRows(replyRows ?? null, key).filter((thread) => !ours.has(thread.thread_id));
  }, [inboxRows, issue, key, replyRows, section, viewer]);
  const askThreads = rootThreads.filter((thread) => thread.kind === "ask");
  const commentThreads = rootThreads.filter((thread) => thread.kind === "comment");
  const askRootReads = useQueries({
    queries: askThreads.map((thread) => ({ ...askQuery(thread.thread_id), ...EVENT_FRESH })),
  });
  const commentRootReads = useQueries({
    queries: commentThreads.map((thread) => ({
      ...commentQuery(thread.thread_id),
      ...EVENT_FRESH,
    })),
  });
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
  const messagesRead = { query: messages, queryKey: messagesQuery.queryKey };
  const posted: readonly KeyedRead<PostRead>[] =
    section === "waiting"
      ? []
      : section === "agents"
        ? [messagesRead]
        : [
            { query: comments, queryKey: commentsQuery.queryKey },
            messagesRead,
            { query: asks, queryKey: asksQuery.queryKey },
          ];
  const reads = posted.map(({ query }) => query);
  const retry = useFailedReads(
    section === "waiting"
      ? [
          { query: replies, queryKey: repliesQuery.queryKey },
          { query: inbox, queryKey: inboxQuery().queryKey },
        ]
      : section === "agents"
        ? [...posted, { query: handoffs, queryKey: handoffsListQuery.queryKey }]
        : posted
  );
  const detailRetry = useFailedReads([
    ...askRootReads.map((query, at) => ({
      query,
      queryKey: askQuery(askThreads[at]?.thread_id).queryKey,
    })),
    ...commentRootReads.map((query, at) => ({
      query,
      queryKey: commentQuery(commentThreads[at]?.thread_id).queryKey,
    })),
  ]);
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
    if (section !== "agents" && commentSources !== undefined) {
      drawn.push({
        from: "comments",
        stream: {
          more: comments.hasNextPage,
          reach: comments.data?.pages.flatMap((page) => page.threads ?? []).at(-1)
            ?.last_activity_at,
          sources: commentSources,
        },
      });
    }
    if (messages.data !== undefined) {
      drawn.push({
        from: "messages",
        stream: {
          more: messages.hasNextPage,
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
  const waiting = useMemo(
    () =>
      replyRows === undefined || inboxRows === undefined
        ? undefined
        : waitingEntries(issue, replyRows, inboxRows, viewer, askRoots),
    [askRoots, inboxRows, issue, replyRows, viewer]
  );
  const handoffRows = handoffs.data;
  const handoffsLost = section === "agents" && neverRead(handoffs);
  const handoffsWaiting = section === "agents" && unanswered(handoffs);
  const streams = streamed?.streams;
  const merged = useMemo(():
    | {
        readonly boundary: string | undefined;
        readonly next: readonly number[];
        readonly rows: readonly IssueThreadsEntry[];
      }
    | undefined => {
    if (section === "waiting") {
      return waiting === undefined ? undefined : { boundary: undefined, next: [], rows: waiting };
    }
    if (streams === undefined || handoffsWaiting) return undefined;
    const unread = new Map((markRows ?? []).map((row) => [row.thread_id, row]));
    const threads = mergeIssueThreads(issue, streams, unread);
    const posts = threads.rows.map((thread): IssueThreadEntry => {
      const ask = askRows.get(thread.thread_id);
      return {
        row: ask === undefined ? { kind: "thread", thread } : { ask, kind: "ask" },
        thread,
      };
    });
    return {
      boundary: threads.boundary,
      next: threads.next,
      rows: placeHandoffs(
        posts,
        entryAt,
        section === "agents" ? (handoffRows ?? []) : [],
        threads.boundary,
        (handoff): IssueHandoffEntry => ({ row: { handoff, kind: "handoff" } })
      ),
    };
  }, [askRows, handoffRows, handoffsWaiting, issue, markRows, section, streams, waiting]);
  const closedRootKey = closedRoots.join(" ");
  const next = merged?.next ?? [];
  const moreReads = streamReads.map(({ error, fetchStatus, isFetchingNextPage, isPaused }) =>
    nextPageRead({ error: error as Error | null, fetchStatus, isFetchingNextPage, isPaused })
  );
  const loadingMore = moreReads.some(readOut);
  const moreFailed = !loadingMore && streamReads.some((read) => read.isFetchNextPageError);
  const lost = reads.filter(neverRead).length + (handoffsLost ? 1 : 0);
  const asked = reads.length + (section === "agents" ? 1 : 0);
  const failed =
    section === "waiting" ? [replies, inbox].some(neverRead) : lost > 0 && lost === asked;
  const fetchNext = () => {
    for (const index of next) void streamReads[index]?.fetchNextPage();
  };
  const reach =
    merged === undefined || section === "waiting" || reads.some(neverRead)
      ? undefined
      : streamReads.reduce<string | null>((latest, read) => {
          const before = read.hasNextPage ? (read.data?.pages.at(-1)?.before ?? null) : null;
          return before !== null && (latest === null || comparePositions(before, latest) > 0)
            ? before
            : latest;
        }, null);
  const holding = useRefill(
    `${key} ${section} ${mine ?? ""}`,
    reach,
    loadingMore || moreFailed || reads.some((read) => read.isFetching),
    fetchNext
  );
  const rows = useSteadyEntries(merged?.rows, holding);
  const closed = useSteadyClosed(commentSources, closedRootKey, holding);
  return {
    closed,
    detailFailed: rootReads.some(neverRead),
    detailRetry,
    error: failed,
    more: next.length === 0 ? undefined : fetchNext,
    moreFailed,
    moreReads,
    partFailed: !failed && lost > 0,
    pending: merged === undefined && !failed,
    retry,
    rows,
    waiting: waiting?.length,
  };
}

const NO_ENTRIES: readonly IssueThreadsEntry[] = [];

function comparePositions(one: string, two: string): number {
  const [oneAt = "", oneId = ""] = one.split(",", 2);
  const [twoAt = "", twoId = ""] = two.split(",", 2);
  return compareTimestamps(oneAt, twoAt) || (oneId < twoId ? -1 : oneId > twoId ? 1 : 0);
}

function useSteadyEntries(
  rows: readonly IssueThreadsEntry[] | undefined,
  holding: boolean
): readonly IssueThreadsEntry[] {
  const held = useRef(new Map<string, IssueThreadsEntry>());
  const drawn = useRef<readonly IssueThreadsEntry[]>(NO_ENTRIES);
  return useMemo(() => {
    if (rows === undefined) {
      drawn.current = NO_ENTRIES;
      return NO_ENTRIES;
    }
    const kept = new Map<string, IssueThreadsEntry>();
    const steady = rows.map((entry) => {
      const id = `${entry.row.kind} ${entryRecord(entry)}`;
      const same = replaceEqualDeep(held.current.get(id), entry);
      kept.set(id, same);
      return same;
    });
    if (holding) {
      for (const entry of drawn.current) {
        const id = `${entry.row.kind} ${entryRecord(entry)}`;
        if (kept.has(id)) continue;
        kept.set(id, entry);
        steady.push(entry);
      }
    }
    held.current = kept;
    drawn.current = steady;
    return steady;
  }, [holding, rows]);
}

function useSteadyClosed(
  sources: readonly IssueThreadSource[] | undefined,
  roots: string,
  holding: boolean
): ReadonlySet<string> {
  const was = useRef<ReadonlySet<string>>(new Set());
  return useMemo(() => {
    const listed = new Set(
      (sources ?? []).flatMap((source) =>
        source.kind === "comment" ? [source.row.comment.id] : []
      )
    );
    const closed = new Set([...closedComments(sources ?? []), ...roots.split(" ").filter(Boolean)]);
    if (holding) {
      for (const id of was.current) if (!listed.has(id)) closed.add(id);
    }
    was.current = closed;
    return closed;
  }, [holding, roots, sources]);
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
  const look = id !== undefined && listed === undefined;
  const [ask, comment, message, handoff] = useQueries({
    queries: [
      { ...askQuery(id), enabled: look, retry: false },
      { ...commentQuery(id), enabled: look, retry: false },
      { ...messageQuery(issue.key, id), enabled: look, retry: false },
      { ...handoffQuery(id ?? ""), enabled: look, retry: false },
    ],
  });
  if (id === undefined) return undefined;
  if (listed !== undefined) {
    return isHandoffEntry(listed)
      ? { handoff: listed.row.handoff, kind: "handoff" }
      : { kind: "row", row: listed.thread };
  }
  if (handoff.data !== undefined) {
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
  const reads = [ask, comment, message, handoff];
  if (reads.some((read) => !read.isError)) return { kind: "opening" };
  return reads.every((read) => notFound(read.error)) ? { kind: "missing" } : { kind: "failed" };
}
