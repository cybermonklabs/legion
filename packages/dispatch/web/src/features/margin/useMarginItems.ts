import type {
  Actor,
  Anchor,
  Artifact,
  Ask,
  Comment,
  CommentWithTrees,
  DecisionEntry,
  DispatchEvent,
  DisplayTree,
} from "@legion/contracts";
import { MAX_THREAD_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import { replaceEqualDeep, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useMemo, useRef, useState } from "react";
import { useLocation } from "react-router-dom";
import { api } from "../../api/client";
import { readAfterOwnEdit } from "../../api/corrected-post";
import { useFilePageReads } from "../../api/file-bytes";
import { useKeptRead, useKeptReads, usePageRead, useReadState } from "../../api/page-error";
import { useReadsOfPins } from "../../api/pin-reads";
import { issueCommentsKey, issueQuery, userStateQuery } from "../../api/queries";
import { sameRead } from "../../api/read-purpose";
import { commentWritten } from "../../api/write-events";
import { compareTimestamps } from "../../lib/timestamps";
import { shownEvents } from "../activity/activity-model";
import type { ComposerOwner } from "../conversation/composer-model";
import { rootOf } from "../conversation/conversation-model";
import type { SaveCommentEdit } from "../conversation/send-request";
import { type DecisionDocuments, decisionDocumentId } from "../decision-card/change-anchor";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { projectArtifactQuery, useProjectArtifact } from "../document/useProjectArtifact";
import { useAsksTakenOut } from "../inbox/outstanding-answers";
import { isDecisionEntry } from "../issue/decision-entries";
import {
  type ConversationPinKind,
  conversationItemId,
  pinnedConversations,
  pinnedEventIds,
} from "../issue/pins";
import { useIssuePageChoice } from "../issue-page/choice";
import { marginlessThreads, parseIssuePath, parseProjectPath } from "../refs/page-routes";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { commentQuery, useNewIssuePageFreshness } from "../refs/reference-target";
import { heldMarginReply } from "./margin-context";
import { type MarginAsksRead, useAnsweredAsks } from "./useAnsweredAsks";
import { type CommentAction, useCommentActionQueue } from "./useCommentActionQueue";

export type MarginTab = "comments" | "pinned";

export type MarginOwner =
  | { kind: "issue"; key: string }
  | { kind: "document"; artifactId: string; project: string; slug: string };

export function composerOwner(owner: MarginOwner): ComposerOwner {
  return owner.kind === "issue"
    ? { issueKey: owner.key, kind: "issue" }
    : { artifactId: owner.artifactId, kind: "artifact", project: owner.project };
}

export function useMarginCommentEdit(editComment: SaveCommentEdit) {
  const [savingCommentEditId, setSavingCommentEditId] = useState<string>();
  const onEdit = useCallback<SaveCommentEdit>(
    async (id, save) => {
      setSavingCommentEditId(id);
      try {
        return await editComment(id, save);
      } finally {
        setSavingCommentEditId(undefined);
      }
    },
    [editComment]
  );
  return { onEdit, savingCommentEditId };
}

export function useMarginOwner(): MarginOwner | undefined {
  const { pathname, search } = useLocation();
  const newPage = useIssuePageChoice()[0] === "outline";
  const issueRoute = marginlessThreads(pathname, newPage)
    ? undefined
    : parseIssuePath(pathname, search);
  const projectRoute = parseProjectPath(pathname, search);
  const document = projectRoute?.kind === "document" ? projectRoute : undefined;
  const artifact = useProjectArtifact(document);
  const issueKey = issueRoute?.key;
  const artifactId = artifact.data?.id;
  const project = document?.project;
  const slug = document?.slug;

  return useMemo(() => {
    if (issueKey !== undefined) {
      return { key: issueKey, kind: "issue" };
    }
    if (project !== undefined && slug !== undefined && artifactId !== undefined) {
      return { artifactId, kind: "document", project, slug };
    }
    return undefined;
  }, [artifactId, issueKey, project, slug]);
}

function useOwnerRefused(
  owner: MarginOwner | undefined,
  newPage: boolean,
  artifact: Artifact | undefined,
  version: number | undefined
): boolean {
  const { kind } = useReadState(
    owner?.kind === "document"
      ? projectArtifactQuery({ kind: "document", project: owner.project, slug: owner.slug })
          .queryKey
      : issueQuery(owner?.key, newPage).queryKey
  );
  const reads = useFilePageReads(
    owner?.kind === "document" ? artifact : undefined,
    version,
    undefined
  );
  return kind === "refused" || reads.some(({ kind }) => kind === "refused");
}

export type MarginItemAction = CommentAction;
export interface DecisionMarginItem {
  readonly blockId: string;
  readonly decision: DecisionEntry;
  readonly documentId: string | undefined;
  readonly id: string;
  readonly kind: "decision";
}
export type MarginItem =
  | { ask: Ask; kind: "ask" }
  | { comment: ThreadComment; kind: "comment"; threadRootId: string }
  | DecisionMarginItem;

export interface MarkPlacement {
  pos: number;
  top: number;
}

export type ThreadComment = Omit<CommentWithTrees, "mentions" | "deliveries"> &
  Partial<Pick<CommentWithTrees, "mentions" | "deliveries">>;

export interface Thread {
  anchor: Anchor | null;
  key: string;
  lastReplyAt: string | undefined;
  replies: ThreadComment[];
  resolved: boolean;
  root: { comment: ThreadComment; kind: "comment" };
}

export interface PinnedConversationCard {
  readonly at: string;
  readonly author: Actor;
  readonly body: string;
  readonly deleted: PostDeletion | null;
  readonly edited: string | null;
  readonly tree?: DisplayTree;
  readonly id: string;
  readonly kind: ConversationPinKind;
  readonly recordId: string;
  readonly issue: string | null;
  readonly questionDocument: string | null | undefined;
}

const NO_PINS: string[] = [];

const pinnedEventBatchSize = 50;

type IssueEventsFetcher = (issueKey: string, options: { ids: string }) => Promise<DispatchEvent[]>;

function pinnedEventBatches(ids: readonly string[]): string[][] {
  const batches: string[][] = [];
  for (let index = 0; index < ids.length; index += pinnedEventBatchSize) {
    batches.push(ids.slice(index, index + pinnedEventBatchSize));
  }
  return batches;
}

function useSameRows<Row>(rows: Row[]): Row[] {
  const last = useRef(rows);
  last.current = replaceEqualDeep(last.current, rows);
  return last.current;
}

export async function fetchPinnedEvents(
  listIssueEvents: IssueEventsFetcher,
  issueKey: string,
  ids: string[]
): Promise<DispatchEvent[]> {
  const events = await Promise.all(
    pinnedEventBatches(ids).map((batch) => listIssueEvents(issueKey, { ids: batch.join(",") }))
  );
  return events.flat().sort((left, right) => left.seq - right.seq);
}

export function pinnedEventQueries(issueKey: string, ids: readonly string[]) {
  return pinnedEventBatches(ids).map((batch) => ({
    queryFn: () => fetchPinnedEvents(api.getIssueEvents.bind(api), issueKey, batch),
    queryKey: ["events", issueKey, "margin-pinned", batch],
  }));
}

function withoutAskThreadReplies(comments: Comment[]): Comment[] {
  const askThreadIds = new Set(
    comments.filter((comment) => comment.ask_id !== null).map((comment) => comment.id)
  );
  let grew = true;
  while (grew) {
    grew = false;
    for (const comment of comments) {
      if (
        !askThreadIds.has(comment.id) &&
        comment.reply_to !== null &&
        askThreadIds.has(comment.reply_to)
      ) {
        askThreadIds.add(comment.id);
        grew = true;
      }
    }
  }
  return comments.filter((comment) => !askThreadIds.has(comment.id));
}
export function anchoredThreadComments(
  comments: Comment[],
  artifactId: string | undefined
): Comment[] {
  if (artifactId === undefined) {
    return [];
  }
  const byId = new Map(comments.map((comment) => [comment.id, comment]));
  return comments.filter((comment) => rootOf(byId, comment).anchor?.artifact_id === artifactId);
}

export function commentThreads(comments: readonly CommentWithTrees[]): Thread[] {
  const byId = new Map(comments.map((comment) => [comment.id, comment]));
  const threads = new Map<string, { replies: Comment[]; root: Comment }>();
  for (const comment of comments) {
    const rootId = rootOf(byId, comment).id;
    const root = byId.get(rootId);
    if (root === undefined) {
      continue;
    }
    const entry = threads.get(rootId) ?? { replies: [], root };
    if (comment.id !== rootId) {
      entry.replies.push(comment);
    }
    threads.set(rootId, entry);
  }
  return [...threads.values()].map(({ replies, root }) => {
    replies.sort(
      (left, right) =>
        compareTimestamps(left.created_at, right.created_at) || left.id.localeCompare(right.id)
    );
    return {
      anchor: root.anchor,
      key: root.id,
      lastReplyAt: replies.at(-1)?.created_at,
      replies,
      resolved: root.resolved || (root.suggestion !== null && root.suggestion.accepted !== null),
      root: { comment: root, kind: "comment" },
    };
  });
}

function marginItemRecord(item: Exclude<MarginItem, DecisionMarginItem>): Ask | ThreadComment {
  return item.kind === "ask" ? item.ask : item.comment;
}

export function marginItemId(item: MarginItem): string {
  return item.kind === "decision" ? item.id : marginItemRecord(item).id;
}

export function marginItemMarkId(item: MarginItem): string | undefined {
  return item.kind === "decision" ? undefined : marginItemRecord(item).anchor?.mark_id;
}

export function marginItemBlockId(item: MarginItem): string | undefined {
  if (item.kind === "decision") return item.blockId;
  const anchor = marginItemRecord(item).anchor;
  return anchor?.orphaned && typeof anchor.block_id === "string" ? anchor.block_id : undefined;
}

export function threadMarkId(thread: Thread): string | undefined {
  return thread.anchor?.mark_id;
}

function anchorPlacement(
  anchor: Anchor | null,
  markPlacements: ReadonlyMap<string, MarkPlacement>,
  blockPlacements: ReadonlyMap<string, MarkPlacement>
): MarkPlacement | undefined {
  if (anchor === null) {
    return undefined;
  }
  if (anchor.orphaned) {
    return typeof anchor.block_id === "string" ? blockPlacements.get(anchor.block_id) : undefined;
  }
  return markPlacements.get(anchor.mark_id);
}

function isInBlock(anchor: Anchor | null, blockFilterId: string | undefined): boolean {
  return blockFilterId === undefined || anchor?.block_id === blockFilterId;
}

interface Placed {
  readonly at: string | null;
  readonly id: string;
  readonly placement: MarkPlacement | undefined;
}

function placedRecord(
  record: Ask | ThreadComment,
  markPlacements: ReadonlyMap<string, MarkPlacement>,
  blockPlacements: ReadonlyMap<string, MarkPlacement>
): Placed {
  return {
    at: record.created_at,
    id: record.id,
    placement: anchorPlacement(record.anchor, markPlacements, blockPlacements),
  };
}

function placedItem(
  item: MarginItem,
  markPlacements: ReadonlyMap<string, MarkPlacement>,
  blockPlacements: ReadonlyMap<string, MarkPlacement>
): Placed {
  return item.kind === "decision"
    ? { at: item.decision.changed_at, id: item.id, placement: blockPlacements.get(item.blockId) }
    : placedRecord(marginItemRecord(item), markPlacements, blockPlacements);
}

function byPlacementThenNewest(left: Placed, right: Placed): number {
  if (left.placement !== undefined && right.placement !== undefined) {
    return left.placement.pos - right.placement.pos;
  }
  if (left.placement !== undefined || right.placement !== undefined) {
    return left.placement === undefined ? 1 : -1;
  }
  if (left.at === null || right.at === null) {
    return Number(left.at === null) - Number(right.at === null) || left.id.localeCompare(right.id);
  }
  return compareTimestamps(right.at, left.at) || left.id.localeCompare(right.id);
}

type OwnerAsk = Ask & { readonly last_reply?: { readonly created_at: string } | null };

function inInboxOrder(asks: readonly OwnerAsk[], comments?: readonly Comment[]): OwnerAsk[] {
  const newest = new Map<string, Comment>();
  for (const comment of comments ?? []) {
    if (comment.ask_id === null) continue;
    const held = newest.get(comment.ask_id);
    const later = held === undefined ? 1 : compareTimestamps(comment.created_at, held.created_at);
    if (later > 0 || (later === 0 && held !== undefined && comment.id > held.id)) {
      newest.set(comment.ask_id, comment);
    }
  }
  const activity = (ask: OwnerAsk) =>
    ask.last_reply?.created_at ?? newest.get(ask.id)?.created_at ?? ask.created_at;
  return [...asks].sort((left, right) => {
    const turn = Number(left.waiting_on !== "human") - Number(right.waiting_on !== "human");
    if (turn !== 0) return turn;
    const moved = compareTimestamps(activity(right), activity(left));
    if (moved !== 0) return moved;
    return left.id === right.id ? 0 : left.id < right.id ? 1 : -1;
  });
}

const NO_THREADS: ReadonlySet<string> = new Set();
const NO_PLACEMENTS: ReadonlyMap<string, boolean> = new Map();

export const issueMarginCommentsKey = (key: string, artifact: string | null | undefined) =>
  ["comments", key, "margin", { artifact }] as const;

async function readIssueMarginComments(
  key: string,
  artifact: string,
  signal: AbortSignal
): Promise<CommentWithTrees[]> {
  const same = sameRead();
  const comments: CommentWithTrees[] = [];
  const readBefore = (cursor: string | undefined) =>
    same(() =>
      api.listCommentThreads(
        key,
        { artifact, before: cursor, limit: MAX_THREAD_PAGE_LIMIT },
        undefined,
        signal
      )
    );
  let before: string | null = null;
  do {
    const page = await readBefore(before ?? undefined);
    for (const { comment, replies } of page.threads ?? []) {
      comments.push(comment);
      if (replies !== null) {
        for (const reply of replies) comments.push(reply);
      }
    }
    before = page.before;
  } while (before !== null);
  return comments.sort(
    (left, right) =>
      compareTimestamps(left.created_at, right.created_at) || left.id.localeCompare(right.id)
  );
}

export function useMarginItems(
  shownOwner: MarginOwner | undefined,
  tab: MarginTab,
  visibleArtifact: Artifact | undefined,
  markPlacements: ReadonlyMap<string, MarkPlacement>,
  blockPlacements: ReadonlyMap<string, MarkPlacement>,
  blockFilterId: string | undefined,
  {
    asksRead,
    documentShown = false,
    held = NO_THREADS,
    issue,
    issueClosed,
    newPage = false,
    pathname = "",
    version,
  }: {
    readonly asksRead?: MarginAsksRead;
    readonly documentShown?: boolean;
    readonly held?: ReadonlySet<string>;
    // kept for one release: compat-objects
    readonly issue?: DecisionDocuments;
    readonly issueClosed?: boolean;
    readonly newPage?: boolean;
    readonly pathname?: string;
    readonly version?: number;
  } = {}
) {
  const ownerRefused = useOwnerRefused(shownOwner, newPage, visibleArtifact, version);
  const owner = ownerRefused ? undefined : shownOwner;
  const issueKey = owner?.kind === "issue" ? owner.key : undefined;
  const artifactId = visibleArtifact?.id;
  const readsOutlineComments = newPage && issueKey !== undefined;
  const readsComments =
    owner?.kind === "document" ||
    readsOutlineComments ||
    (issueKey !== undefined && artifactId !== undefined);
  const commentsQueryKey =
    owner?.kind === "issue"
      ? newPage
        ? issueCommentsKey(owner.key)
        : issueMarginCommentsKey(owner.key, artifactId)
      : owner?.kind === "document"
        ? ["artifact", owner.artifactId, "comments"]
        : ["comments", undefined];
  const freshness = useNewIssuePageFreshness();
  const comments = useQuery({
    enabled: readsComments,
    queryKey: commentsQueryKey,
    queryFn: (context) => {
      if (owner?.kind === "document") return api.listArtifactComments(owner.artifactId);
      if (readsOutlineComments && issueKey !== undefined) return api.listComments(issueKey);
      if (issueKey !== undefined && artifactId !== undefined) {
        return readIssueMarginComments(issueKey, artifactId, context.signal);
      }
      throw new Error("Margin comments require a displayed artifact.");
    },
    ...freshness,
  });
  const commentsRead = usePageRead(commentsQueryKey, comments);
  const commentsOfPins = useKeptRead(commentsQueryKey, comments);
  const userState = useQuery({ ...userStateQuery(), enabled: owner?.kind === "issue" });
  const dismissed =
    owner?.kind === "issue" ? (userState.data?.[owner.key]?.dismissed ?? NO_PINS) : NO_PINS;
  const pinnedIds = pinnedEventIds(dismissed);
  const readsPins = tab === "pinned" && issueKey !== undefined;
  const eventPinQueries = readsPins ? pinnedEventQueries(issueKey, pinnedIds) : [];
  const pinnedEventResults = useQueries({ queries: eventPinQueries });
  const pinnedEventReads = useKeptReads(
    eventPinQueries.map(({ queryKey }) => queryKey),
    pinnedEventResults
  );
  const pinned = useSameRows(
    shownEvents(pinnedEventResults.flatMap(({ data }) => data ?? [])).sort(
      (left, right) => left.seq - right.seq
    )
  );
  const showsDecisions =
    owner?.kind === "issue" && visibleArtifact?.primary === true && documentShown;
  const answeredAsks = useAnsweredAsks(
    owner,
    visibleArtifact?.id,
    {
      everyAskAtOnce: asksRead?.everyAskAtOnce ?? !(showsDecisions && tab === "comments"),
      issueRead: asksRead?.issueRead ?? true,
    },
    tab === "pinned"
  );
  usePageReadsPending(owner !== undefined && answeredAsks.pending);
  const pinnedMarkers = useMemo(() => pinnedConversations(dismissed), [dismissed]);
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
  const pinnedMessageIds = useMemo(
    () => pinnedMarkers.filter((marker) => marker.kind === "message").map((marker) => marker.id),
    [pinnedMarkers]
  );
  const pinnedMessageQueries = readsPins
    ? pinnedMessageIds.map((id) => messageQuery(issueKey, id))
    : [];
  const pinnedMessageResults = useQueries({ queries: pinnedMessageQueries });
  const pinnedMessageReads = useKeptReads(
    pinnedMessageQueries.map(({ queryKey }) => queryKey),
    pinnedMessageResults
  );
  const pinnedMessageRows = useSameRows(pinnedMessageResults.map(({ data }) => data));
=======
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  const scopedComments = useMemo(
    () => new Map((comments.data ?? []).map((comment) => [comment.id, comment])),
    [comments.data]
  );
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
  const pinnedCommentQueries =
    readsPins && !(comments.isPending && comments.isFetching)
      ? pinnedMarkers
          .filter(({ id, kind }) => kind === "comment" && !scopedComments.has(id))
          .map(({ id }) => commentQuery(id))
      : [];
  const pinnedCommentResults = useQueries({ queries: pinnedCommentQueries });
  const pinnedCommentReads = useKeptReads(
    pinnedCommentQueries.map(({ queryKey }) => queryKey),
    pinnedCommentResults
=======
  const pinnedCommentReads = useQueries({
    queries:
      issueKey !== undefined && tab === "pinned" && !(comments.isPending && comments.isFetching)
        ? pinnedMarkers
            .filter(({ id, kind }) => kind === "comment" && !scopedComments.has(id))
            .map(({ id }) => commentQuery(id))
        : [],
    combine: (reads) => reads.map(({ data }) => data?.comment),
  });
  const readsWords = tab === "pinned" && issueKey !== undefined;
  const pinnedAsksKey = issueAsksQuery(issueKey ?? "").queryKey;
  const sourceReads = useReadAfterGap(
    readsWords
      ? pinnedMarkers.flatMap<QueryKey>(({ id, kind }) =>
          kind === "ask"
            ? [answeredAsks.allReadKey(id) ?? pinnedAsksKey]
            : kind === "comment"
              ? [scopedComments.has(id) ? commentsQueryKey : commentQuery(id).queryKey]
              : []
        )
      : []
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  );
  const pinnedCommentRows = useSameRows(pinnedCommentResults.map(({ data }) => data?.comment));
  const pinnedCards = useMemo<PinnedConversationCard[]>(() => {
    const asks = new Map(answeredAsks.all.map((ask) => [ask.id, ask]));
    const pinnedComments = new Map<string, CommentWithTrees>();
    for (const comment of pinnedCommentRows) {
      if (comment !== undefined && comment.issue_key === issueKey) {
        pinnedComments.set(comment.id, comment);
      }
    }
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
    const messages = new Map(
      pinnedMessageRows.flatMap((read) =>
        read === undefined ? [] : [[read.message.id, read] as const]
      )
    );
    return pinnedMarkers.flatMap(({ id, kind }) => {
      const record =
        kind === "ask"
          ? asks.get(id)
          : kind === "comment"
            ? (scopedComments.get(id) ?? pinnedComments.get(id))
            : messages.get(id);
      if (record === undefined) {
=======
    return pinnedMarkers.flatMap<PinnedConversationCard>(({ id, kind }) => {
      const item = conversationItemId(kind, id);
      const row =
        kind === "ask" ? asks.get(id) : (scopedComments.get(id) ?? pinnedComments.get(id));
      const read = reads.get(item) ?? "answered";
      if (read !== "answered") {
        return row === undefined
          ? []
          : [{ id: item, kind, reading: read === "reading", recordId: id, words: undefined }];
      }
      if (row === undefined) {
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
        return [];
      }
      const post = "question" in row ? undefined : row;
      return [
        {
          at: row.created_at,
          author: row.author,
          body: "question" in row ? row.question : row.body,
          deleted: postDeletion(post),
          edited: post?.edited_at ?? null,
          tree: "question" in row ? row.question_tree : row.body_tree,
          id: conversationItemId(kind, id),
          kind,
          recordId: id,
          issue: row.issue_key,
          questionDocument: row.question_document,
        },
      ];
    });
  }, [
    answeredAsks.all,
    issueKey,
    pinnedCommentRows,
    pinnedMarkers,
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
    pinnedMessageRows,
=======
    readsWords,
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
    scopedComments,
  ]);
  const everyOpenAsk = owner?.kind === "document" || issueClosed === false;
  const takenOut = useAsksTakenOut();
  const askComments = owner?.kind === "document" ? comments.data : undefined;
  const [drawnAsks, setDrawnAsks] = useState<{
    pathname: string;
    artifactId: string | undefined;
    ids: ReadonlySet<string>;
  }>();
  const drawnHere =
    drawnAsks?.pathname === pathname && drawnAsks.artifactId === artifactId
      ? drawnAsks.ids
      : undefined;
  const { needsYou, visibleOpenAsks } = useMemo(() => {
    const visible = new Set(answeredAsks.asks.map((ask) => ask.id));
    const open = answeredAsks.listed.filter(
      (ask) =>
        ask.state === "open" &&
        isInBlock(ask.anchor, blockFilterId) &&
        (everyOpenAsk || visible.has(ask.id)) &&
        ((visible.has(ask.id) && drawnHere?.has(ask.id)) ||
          (!answeredAsks.listedAnswered(ask.id) &&
            !takenOut(ask.id, answeredAsks.listedReadAt(ask.id))))
    );
    return {
      needsYou: everyOpenAsk ? inInboxOrder(open, askComments) : open,
      visibleOpenAsks: new Set(open.filter((ask) => visible.has(ask.id)).map((ask) => ask.id)),
    };
  }, [
    answeredAsks.asks,
    answeredAsks.listed,
    answeredAsks.listedAnswered,
    answeredAsks.listedReadAt,
    blockFilterId,
    askComments,
    drawnHere,
    everyOpenAsk,
    takenOut,
  ]);
  if (
    drawnHere === undefined ||
    drawnHere.size !== visibleOpenAsks.size ||
    [...visibleOpenAsks].some((id) => !drawnHere.has(id))
  ) {
    setDrawnAsks({ artifactId, ids: visibleOpenAsks, pathname });
  }
  const openAskCount = needsYou.length;
  const anchoredAsks = useMemo(
    () =>
      answeredAsks.asks.filter(
        (ask) => ask.state !== "open" && isInBlock(ask.anchor, blockFilterId)
      ),
    [answeredAsks.asks, blockFilterId]
  );
  const ownerKind = owner?.kind;
  const allThreads = useMemo(() => {
    const visibleComments =
      ownerKind === "document"
        ? (comments.data ?? [])
        : anchoredThreadComments(comments.data ?? [], visibleArtifact?.id);
    return commentThreads(withoutAskThreadReplies(visibleComments)).filter((thread) =>
      isInBlock(thread.anchor, blockFilterId)
    );
  }, [blockFilterId, comments.data, ownerKind, visibleArtifact?.id]);
  const compareThreads = useCallback(
    (left: Thread, right: Thread) =>
      byPlacementThenNewest(
        placedRecord(left.root.comment, markPlacements, blockPlacements),
        placedRecord(right.root.comment, markPlacements, blockPlacements)
      ),
    [blockPlacements, markPlacements]
  );
  const sortedThreads = useMemo(
    () => [...allThreads].sort(compareThreads),
    [allThreads, compareThreads]
  );
  const [heldPlacement, setHeldPlacement] = useState(NO_PLACEMENTS);
  const placement = useMemo(() => {
    const next = new Map<string, boolean>();
    for (const thread of sortedThreads) {
      if (heldMarginReply(thread, held) !== undefined) {
        next.set(thread.key, heldPlacement.get(thread.key) ?? thread.resolved);
      }
    }
    return next;
  }, [held, heldPlacement, sortedThreads]);
  if (
    placement.size !== heldPlacement.size ||
    [...placement].some(([key, resolved]) => heldPlacement.get(key) !== resolved)
  ) {
    setHeldPlacement(placement);
  }
  const threads = useMemo(
    () => sortedThreads.filter((thread) => !(placement.get(thread.key) ?? thread.resolved)),
    [placement, sortedThreads]
  );
  const resolvedThreads = useMemo(
    () => sortedThreads.filter((thread) => placement.get(thread.key) ?? thread.resolved),
    [placement, sortedThreads]
  );
  const decisionsView = useQuery({
    ...issueDecisionsQuery(issueKey ?? "", showsDecisions, "spec-marks"),
    ...freshness,
  });
  const specRefKey = visibleArtifact?.ref_key;
  const decisions = useMemo<DecisionMarginItem[]>(() => {
    if (!showsDecisions) return [];
    const decisionItems = (decisionsView.data?.entries ?? []).flatMap((decision) => {
      if (decision.replaced || !isDecisionEntry(decision)) return [];
      const nodes = new Map<string, string>();
      for (const link of decision.shaped ?? []) {
        const blockId = link.to.block_id;
        if (blockId !== undefined && link.to.id.startsWith(`${specRefKey}#`)) {
          nodes.set(link.to.id, blockId);
        }
      }
      // kept for one release: compat-objects
      const documentId = decisionDocumentId(issue, decision);
      return [...nodes]
        .filter(([, blockId]) => blockFilterId === undefined || blockId === blockFilterId)
        .map(([node, blockId]) => ({
          blockId,
          decision,
          documentId,
          id: `decision:${decision.node.id}:${node}`,
          kind: "decision" as const,
        }));
    });
    return decisionItems.sort((left, right) =>
      byPlacementThenNewest(
        placedItem(left, markPlacements, blockPlacements),
        placedItem(right, markPlacements, blockPlacements)
      )
    );
  }, [
    blockFilterId,
    blockPlacements,
    decisionsView.data,
    issue,
    markPlacements,
    showsDecisions,
    specRefKey,
  ]);
  const items = useMemo<MarginItem[]>(() => {
    const commentItems = sortedThreads.map(({ root }) => ({
      comment: root.comment,
      kind: "comment" as const,
      threadRootId: root.comment.id,
    }));
    const anchored: MarginItem[] = [
      ...anchoredAsks.map((ask) => ({ ask, kind: "ask" as const })),
      ...commentItems,
      ...decisions,
    ];
    return anchored.sort((left, right) =>
      byPlacementThenNewest(
        placedItem(left, markPlacements, blockPlacements),
        placedItem(right, markPlacements, blockPlacements)
      )
    );
  }, [anchoredAsks, blockPlacements, decisions, markPlacements, sortedThreads]);
  const marginItems = useMemo<MarginItem[]>(
    () => [...needsYou.map((ask) => ({ ask, kind: "ask" as const })), ...items],
    [items, needsYou]
  );
  const { actionFailures, editComment, mutateItem, pendingActions, retryItem } =
    useMarginCommentActions(owner, commentsQueryKey, comments.data);

  const pins = (kind: ConversationPinKind) => pinnedMarkers.some((marker) => marker.kind === kind);
  useReadsOfPins([
    ...pinnedMessageReads,
    ...pinnedCommentReads,
    ...(readsPins && pins("comment") ? [commentsRead] : []),
    ...(readsPins && pins("ask") ? answeredAsks.reads : []),
  ]);

  return {
    actionFailures,
    answeredAsksReads: answeredAsks.reads,
    answeredAsksPending:
      answeredAsks.pending ||
      answeredAsks.reads.some(
        ({ error, fetchStatus }) => error !== undefined && fetchStatus !== "idle"
      ),
    commentsFailure: commentsRead.error === undefined ? undefined : commentsRead,
    commentsPending: readsComments && comments.isPending,
    commentRecords: comments.data ?? [],
    decisions,
    editComment,
    items,
    marginItems,
    needsYou,
    mutateItem,
    openAskCount,
    ownerRefused,
    pendingActions,
    pinned,
    pinnedAsks: answeredAsks.pinned,
    pinnedConversations: pinnedCards,
    pinnedReads: [
      ...pinnedEventReads,
      ...pinnedMessageReads,
      ...pinnedCommentReads,
      ...(answeredAsks.pinned === undefined ? [] : [answeredAsks.pinned]),
      ...(readsComments && pins("comment") && commentsOfPins.kind !== "failed"
        ? [commentsOfPins]
        : []),
    ],
    pinnedIds,
    resolvedThreads,
    isClosed: owner?.kind === "document" ? false : undefined,
    retryItem,
    threads,
  };
}

export function useMarginCommentActions(
  owner: MarginOwner | undefined,
  commentsQueryKey: readonly unknown[],
  comments: readonly ThreadComment[] | undefined
) {
  const queryClient = useQueryClient();
  const actions = useCommentActionQueue<{
    key: readonly unknown[];
    previous: Comment[] | undefined;
  }>({
    comments,
    holds: ({ id, kind }) => ({ endsOn: commentWritten(id, kind), keys: [commentsQueryKey] }),
    issue: owner?.kind === "issue" ? owner.key : undefined,
    onError: (_error, _input, context) => {
      const key = context?.key ?? commentsQueryKey;
      queryClient.setQueryData(key, context?.previous);
      void queryClient.invalidateQueries({ queryKey: key });
    },
    onMutate: async ({ id, kind }) => {
      const key = commentsQueryKey;
      await queryClient.cancelQueries({ queryKey: key });
      const previous = queryClient.getQueryData<Comment[]>(key);
      queryClient.setQueryData<Comment[]>(key, (current) =>
        current?.map((comment) => {
          if (comment.id !== id) {
            return comment;
          }
          if (kind === "reopen") {
            return { ...comment, resolved: false, resolved_at: null, resolved_by: null };
          }
          if (kind === "resolve") {
            return { ...comment, resolved: true };
          }
          return comment.suggestion === null
            ? comment
            : {
                ...comment,
                resolved: true,
                suggestion: { ...comment.suggestion, accepted: kind === "accept" },
              };
        })
      );
      return { key, previous };
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: commentsQueryKey });
      if (owner?.kind === "issue") {
        void queryClient.invalidateQueries({ queryKey: ["issue", owner.key] });
      } else if (owner?.kind === "document") {
        void queryClient.invalidateQueries({ queryKey: ["artifact", owner.artifactId] });
      }
    },
  });
  const editComment: SaveCommentEdit = async (id, save) => {
    const saved = await save();
    void readAfterOwnEdit(queryClient, commentsQueryKey, id);
    return saved;
  };
  return { ...actions, editComment };
}
