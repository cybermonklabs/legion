import type {
  Actor,
  Artifact,
  ArtifactVersionBlob,
  ArtifactVersionContent,
  AskThread,
  AskThreadPage,
  AskThreadRow,
  CommentEventPayload,
  CommentRead,
  CommentThreadPage,
  CommentWithTrees,
  DispatchEvent,
  DisplayTree,
  GraphEdge,
  GraphReferences,
  IDCandidate,
  IssueDetails,
  IssueReferencesAnswer,
  MessageEventPayload,
  MessageRead,
  MessageThreadPage,
  MessageWithTrees,
  MyAnswerRow,
  MyAnswersResponse,
  MyRepliesResponse,
  MyReplyRow,
  ReferenceLink,
  ReferenceTarget,
  ReplyBlockWithTrees,
  Version,
} from "@legion/contracts";
import type {
  PageOfPersonNode,
  PageOfVersion,
  PersonNode,
  ReferencedByRowsV2,
  SearchResult,
  SearchResultsV2,
} from "@legion/contracts/dispatch-api-v2";
import { type InfiniteData, type QueryKey, replaceEqualDeep } from "@tanstack/react-query";

import type { PostDeletion } from "../features/refs/post-marks";
import { compareTimestamps, isTimestamp } from "../lib/timestamps";

import { ApiError, ambiguousItems } from "./client";
import { rowsOf } from "./event-refresh";
import type { ReferenceTargetsAnswer } from "./queries";

export type PostMark =
  | { readonly kind: "edited"; readonly at: string }
  | { readonly kind: "deleted"; readonly deletion: PostDeletion; readonly quoteCleared: boolean };

type RenamedVersion = NonNullable<CommentEventPayload["renamed_version"]>;

export interface CorrectedPost {
  readonly kind: "comment" | "message";
  readonly id: string;
  readonly blockNodes: string;
  readonly mark: PostMark;
  readonly names: ((address: string) => boolean) | undefined;
  readonly renamedVersion: RenamedVersion | undefined;
}

export type FamilyWrite = (answer: unknown, post: CorrectedPost, queryKey: QueryKey) => unknown;

export function ofKind(kind: CorrectedPost["kind"], write: FamilyWrite): FamilyWrite {
  return (answer, post, queryKey) =>
    post.kind === kind ? write(answer, post, queryKey) : undefined;
}

export function markEach<T>(
  items: readonly T[] | null | undefined,
  mark: (item: T) => T | undefined
): T[] | undefined {
  if (items === null || items === undefined) {
    return undefined;
  }
  const marked = items.map((item) => mark(item));
  return marked.some((item) => item !== undefined)
    ? items.map((item, at) => marked[at] ?? item)
    : undefined;
}

function renamedVersions(
  versions: readonly Version[] | null | undefined,
  renamed: RenamedVersion
): Version[] | undefined {
  return markEach(versions, (version) =>
    version.number === renamed.number && version.summary !== renamed.summary
      ? { ...version, summary: renamed.summary }
      : undefined
  );
}

export function withRenamedVersion<D extends Pick<Artifact, "id" | "versions">>(
  document: D,
  post: CorrectedPost
): D | undefined {
  const renamed = post.renamedVersion;
  if (renamed === undefined || document.id !== renamed.artifact_id) {
    return undefined;
  }
  const versions = renamedVersions(document.versions, renamed);
  return versions === undefined ? undefined : { ...document, versions };
}

export function renamedVersionInPages(
  answer: InfiniteData<PageOfVersion>,
  post: CorrectedPost,
  queryKey: QueryKey
): InfiniteData<PageOfVersion> | undefined {
  const renamed = post.renamedVersion;
  if (renamed === undefined || queryKey[1] !== renamed.artifact_id) return undefined;
  return markedPages(answer, (page) => {
    const items = renamedVersions(page.items, renamed);
    return items && { ...page, items };
  });
}

export function renamedVersionInIssue(
  issue: IssueDetails,
  post: CorrectedPost
): IssueDetails | undefined {
  const artifacts = markEach(issue.artifacts, (artifact) => withRenamedVersion(artifact, post));
  return artifacts === undefined ? undefined : { ...issue, artifacts };
}

export function renamedVersionRead(
  read: ArtifactVersionContent | ArtifactVersionBlob,
  post: CorrectedPost,
  queryKey: QueryKey
): ArtifactVersionContent | undefined {
  const renamed = post.renamedVersion;
  const number = queryKey[2] === "version" ? queryKey[3] : queryKey[2];
  if (renamed === undefined || queryKey[1] !== renamed.artifact_id || number !== renamed.number) {
    return undefined;
  }
  return "summary" in read && read.summary !== renamed.summary
    ? { ...read, summary: renamed.summary }
    : undefined;
}

export function isPages<P>(answer: unknown): answer is InfiniteData<P> {
  return (
    typeof answer === "object" &&
    answer !== null &&
    "pages" in answer &&
    Array.isArray(answer.pages)
  );
}

export function markedPages<P>(
  answer: InfiniteData<P>,
  mark: (page: P) => P | undefined
): InfiniteData<P> | undefined {
  const pages = markEach(answer.pages, mark);
  return pages === undefined ? undefined : { ...answer, pages };
}

function deletionMarks(deletion: PostDeletion): { deleted_at: string; deleted_by?: Actor } {
  return deletion.by === null
    ? { deleted_at: deletion.at }
    : { deleted_at: deletion.at, deleted_by: deletion.by };
}

function editedAfter(current: string | null | undefined, at: string): string {
  return typeof current === "string" &&
    isTimestamp(current) &&
    isTimestamp(at) &&
    compareTimestamps(current, at) > 0
    ? current
    : at;
}

function deletedAnchor<A extends { readonly quote?: string }>(anchor: A, quoteCleared: boolean): A {
  return quoteCleared ? { ...anchor, quote: "" } : anchor;
}

function markedReplyBlock(
  block: ReplyBlockWithTrees | null,
  post: CorrectedPost
): ReplyBlockWithTrees | undefined {
  if (block === null || !block.node.startsWith(post.blockNodes)) {
    return undefined;
  }
  if (post.mark.kind === "edited") {
    return { ...block, edited_at: editedAfter(block.edited_at, post.mark.at) };
  }
  const { deleted_by: _by, text_tree: _tree, ...kept } = block;
  return { ...kept, ...deletionMarks(post.mark.deletion), removed: true, text: "" };
}

function markedComment(
  comment: CommentWithTrees,
  post: CorrectedPost
): CommentWithTrees | undefined {
  const block = markedReplyBlock(comment.reply_block, post);
  if (comment.id !== post.id) {
    return block === undefined ? undefined : { ...comment, reply_block: block };
  }
  if (post.mark.kind === "edited") {
    return { ...comment, edited_at: editedAfter(comment.edited_at, post.mark.at) };
  }
  const { deletion, quoteCleared } = post.mark;
  const { body_tree: _tree, ...kept } = comment;
  return {
    ...kept,
    anchor: kept.anchor === null ? null : deletedAnchor(kept.anchor, quoteCleared),
    body: "",
    deleted_at: deletion.at,
    deleted_by: deletion.by,
    suggestion: null,
  };
}

export function markedComments(
  answer: unknown,
  post: CorrectedPost
): CommentWithTrees[] | undefined {
  return markEach(rowsOf<CommentWithTrees>(answer), (comment) => markedComment(comment, post));
}

export function markedCommentRead(read: CommentRead, post: CorrectedPost): CommentRead | undefined {
  const root = markedComment(read.comment, post);
  const replies = markEach(read.replies, (reply) => markedComment(reply, post));
  return root === undefined && replies === undefined
    ? undefined
    : { ...read, comment: root ?? read.comment, replies: replies ?? read.replies };
}

export function markedCommentThreadPage(
  page: CommentThreadPage,
  post: CorrectedPost
): CommentThreadPage | undefined {
  const threads = markEach(page.threads, (thread) => {
    const read = markedCommentRead(thread, post);
    return read === undefined ? undefined : { ...thread, ...read };
  });
  return threads === undefined ? undefined : { ...page, threads };
}

export function markedAskThread<T extends Pick<AskThread, "replies">>(
  thread: T,
  post: CorrectedPost
): T | undefined {
  const replies = markEach(thread.replies, (reply) => markedComment(reply, post));
  return replies === undefined ? undefined : { ...thread, replies };
}

export function markedAskRows(answer: unknown, post: CorrectedPost): unknown[] | undefined {
  return markEach(rowsOf<{ readonly thread?: AskThread | null }>(answer), (row) => {
    const thread =
      row.thread === undefined || row.thread === null
        ? undefined
        : markedAskThread(row.thread, post);
    return thread === undefined ? undefined : { ...row, thread };
  });
}

export function markedAskThreadPage(
  page: AskThreadPage,
  post: CorrectedPost
): AskThreadPage | undefined {
  const threads = markedAskRows(page.threads, post) as AskThreadRow[] | undefined;
  return threads === undefined ? undefined : { ...page, threads };
}

export function markedAnswerPage(
  page: MyAnswersResponse,
  post: CorrectedPost
): MyAnswersResponse | undefined {
  const rows = markEach(page.rows, (row) => markedAnswerRow(row, post));
  return rows === undefined ? undefined : { ...page, rows };
}

function markedAnswerRow(row: MyAnswerRow, post: CorrectedPost): MyAnswerRow | undefined {
  const { reply } = row;
  if (reply === undefined || reply.id !== post.id) {
    return undefined;
  }
  if (post.mark.kind === "edited") {
    return { ...row, reply: { ...reply, edited_at: editedAfter(reply.edited_at, post.mark.at) } };
  }
  const { body_tree: _tree, deleted_by: _by, ...kept } = reply;
  return { ...row, reply: { ...kept, ...deletionMarks(post.mark.deletion), body: "" } };
}

function markedMessage(
  message: MessageWithTrees,
  post: CorrectedPost
): MessageWithTrees | undefined {
  const block = markedReplyBlock(message.reply_block, post);
  if (message.id !== post.id) {
    return block === undefined ? undefined : { ...message, reply_block: block };
  }
  if (post.mark.kind === "edited") {
    return { ...message, edited_at: editedAfter(message.edited_at, post.mark.at) };
  }
  const { body_tree: _tree, ...kept } = message;
  return {
    ...kept,
    body: "",
    deleted_at: post.mark.deletion.at,
    deleted_by: post.mark.deletion.by,
  };
}

export function markedMessageRead(read: MessageRead, post: CorrectedPost): MessageRead | undefined {
  const root = markedMessage(read.message, post);
  const replies = markEach(read.replies, (reply) => markedMessage(reply, post));
  return root === undefined && replies === undefined
    ? undefined
    : { ...read, message: root ?? read.message, replies: replies ?? read.replies };
}

export function markedMessageReads(
  answer: unknown,
  post: CorrectedPost
): MessageRead[] | undefined {
  return markEach(rowsOf<MessageRead>(answer), (read) => markedMessageRead(read, post));
}

export function markedMessageThreadPage(
  page: MessageThreadPage,
  post: CorrectedPost
): MessageThreadPage | undefined {
  const threads = markEach(page.threads, (thread) => {
    const read = markedMessageRead(thread, post);
    return read === undefined ? undefined : { ...thread, ...read };
  });
  return threads === undefined ? undefined : { ...page, threads };
}

const POST_BODY_EVENTS: Record<
  CorrectedPost["kind"],
  Partial<Record<DispatchEvent["type"], true>>
> = {
  comment: {
    "comment.anchor_refreshed": true,
    "comment.answered": true,
    "comment.created": true,
    "comment.edited": true,
    "comment.reopened": true,
    "comment.resolved": true,
    "suggestion.accepted": true,
    "suggestion.rejected": true,
  },
  message: { "message.answered": true, "message.created": true, "message.edited": true },
};

type PostEvent = Extract<
  DispatchEvent,
  { readonly payload: CommentEventPayload | MessageEventPayload }
>;

function carriesPostBody(event: DispatchEvent, kind: CorrectedPost["kind"]): event is PostEvent {
  return POST_BODY_EVENTS[kind][event.type] === true;
}

const POST_WORD_TREES: readonly string[] = ["payload.body", "payload.suggestion.replace_with"];

export function markedEvent(event: DispatchEvent, post: CorrectedPost): DispatchEvent | undefined {
  if (!carriesPostBody(event, post.kind) || event.payload.id !== post.id) {
    return undefined;
  }
  const { mark } = post;
  if (mark.kind === "edited") {
    const editedAt = editedAfter(event.payload.edited_at, mark.at);
    return { ...event, payload: { ...event.payload, edited_at: editedAt } } as DispatchEvent;
  }
  const deleted = { deleted_at: mark.deletion.at, deleted_by: mark.deletion.by };
  const trees = withoutPostTrees(event.trees);
  if ("suggestion" in event.payload) {
    const { body: _body, body_truncated: _cut, suggestion: _suggestion, ...kept } = event.payload;
    const anchor =
      kept.anchor === null || kept.anchor === undefined
        ? kept.anchor
        : deletedAnchor(kept.anchor, mark.quoteCleared);
    return { ...event, payload: { ...kept, anchor, ...deleted }, trees } as DispatchEvent;
  }
  const { body: _text, body_truncated: _truncated, ...kept } = event.payload;
  return { ...event, payload: { ...kept, ...deleted }, trees } as DispatchEvent;
}

function withoutPostTrees(
  trees: Readonly<Record<string, DisplayTree>> | undefined
): Readonly<Record<string, DisplayTree>> | undefined {
  if (trees === undefined) return undefined;
  return Object.fromEntries(
    Object.entries(trees).filter(([path]) => !POST_WORD_TREES.includes(path))
  );
}

export function isThreadPage(answer: unknown): answer is MyRepliesResponse {
  return (
    typeof answer === "object" && answer !== null && "rows" in answer && Array.isArray(answer.rows)
  );
}

export function markedThreadPage(
  page: MyRepliesResponse,
  post: CorrectedPost
): MyRepliesResponse | undefined {
  const rows = markEach(page.rows, (row) => markedThreadRow(row, post));
  return rows === undefined ? undefined : { ...page, rows };
}

function markedThreadRow(row: MyReplyRow, post: CorrectedPost): MyReplyRow | undefined {
  const replyKind = row.kind === "message" || row.kind === "agent" ? "message" : "comment";
  const root = row.kind === post.kind && row.thread_id === post.id;
  const reply = replyKind === post.kind && row.reply.id === post.id;
  if (post.mark.kind === "edited") {
    return root ? { ...row, edited_at: editedAfter(row.edited_at, post.mark.at) } : undefined;
  }
  if (!root && !reply) {
    return undefined;
  }
  const { deletion, quoteCleared } = post.mark;
  const marks = deletionMarks(deletion);
  let marked = row;
  if (root) {
    const { anchor, deleted_by: _by, ...rootKept } = row;
    marked = {
      ...rootKept,
      ...(anchor === undefined ? {} : { anchor: deletedAnchor(anchor, quoteCleared) }),
      ...marks,
      subject: "",
    };
  }
  if (reply) {
    const { deleted_by: _by, ...replyKept } = row.reply;
    marked = { ...marked, reply: { ...replyKept, ...marks, first_line: "" } };
  }
  return marked;
}

export function markedPersonPage(
  page: PageOfPersonNode,
  post: CorrectedPost
): PageOfPersonNode | undefined {
  const items = markEach(page.items, (row) =>
    row.kind === post.kind && row.id === post.id ? markedPersonNode(row, post.mark) : undefined
  );
  return items === undefined ? undefined : { ...page, items };
}

function markedPersonNode(row: PersonNode, mark: PostMark): PersonNode {
  if (mark.kind === "edited") {
    return { ...row, edited_at: editedAfter(row.edited_at, mark.at) };
  }
  const { deleted_by: _by, title_piece: _piece, title_tree: _tree, ...kept } = row;
  return { ...kept, ...deletionMarks(mark.deletion), title: "" };
}

export function markedSearch(
  answer: SearchResultsV2,
  post: CorrectedPost
): SearchResultsV2 | undefined {
  const items = markEach(answer.items, (hit) =>
    hit.kind === post.kind && hit.id === post.id ? markedHit(hit, post.mark) : undefined
  );
  return items === undefined ? undefined : { ...answer, items };
}

function markedHit(hit: SearchResult, mark: PostMark): SearchResult {
  if (mark.kind === "edited") {
    return { ...hit, edited_at: editedAfter(hit.edited_at, mark.at) };
  }
  const { deleted_by: _by, snippet_tree: _tree, ...kept } = hit;
  return { ...kept, ...deletionMarks(mark.deletion), snippet: "" };
}

export function markedRefusal(refusal: ApiError, post: CorrectedPost): ApiError | undefined {
  const candidates = markEach(ambiguousItems(refusal), (item) => {
    const marked = markedItem(item, post);
    return marked === undefined || replaceEqualDeep(item, marked) === item ? undefined : marked;
  });
  return candidates === undefined
    ? undefined
    : new ApiError(
        refusal.status,
        { candidates, code: refusal.code, error: refusal.message, state: refusal.state },
        refusal.retryAfterMs
      );
}

function markedItem(item: IDCandidate, post: CorrectedPost): IDCandidate | undefined {
  return item.kind === post.kind && item.id === post.id
    ? markedCandidate(item, post.mark)
    : undefined;
}

function markedCandidate(item: IDCandidate, mark: PostMark): IDCandidate {
  if (mark.kind === "edited") {
    return { ...item, edited_at: editedAfter(item.edited_at, mark.at) };
  }
  const { deleted_by: _by, first_line: _words, ...kept } = item;
  return { ...kept, ...deletionMarks(mark.deletion) };
}

export function markedGraphRead(
  read: GraphReferences,
  post: CorrectedPost
): GraphReferences | undefined {
  const node = markedGraphNode(read.node, post);
  const edges = markEach(read.edges, (edge) => markedEdge(edge, post));
  return node === undefined && edges === undefined
    ? undefined
    : { ...read, edges: edges ?? read.edges, node: node ?? read.node };
}

export function markedReferencedByPage(
  page: ReferencedByRowsV2,
  post: CorrectedPost
): ReferencedByRowsV2 | undefined {
  const items = markEach(page.items, (edge) => markedEdge(edge, post));
  return items === undefined ? undefined : { ...page, items };
}

function markedEdge(edge: GraphEdge, post: CorrectedPost): GraphEdge | undefined {
  const node = markedGraphNode(edge.node as GraphReferences["node"], post);
  if (node === undefined) {
    return undefined;
  }
  if (post.mark.kind === "edited") {
    return { ...edge, node };
  }
  const { excerpt: _excerpt, ...kept } = edge;
  return { ...kept, node };
}

export function markedIssueReferences(
  answer: IssueReferencesAnswer,
  post: CorrectedPost
): IssueReferencesAnswer | undefined {
  const mark = (row: ReferenceLink) => markedReferenceLink(row, post);
  const links = markEach(answer.links, mark);
  const linkedFrom = markEach(answer.linked_from, mark);
  return links === undefined && linkedFrom === undefined
    ? undefined
    : { ...answer, links: links ?? answer.links, linked_from: linkedFrom ?? answer.linked_from };
}

function markedReferenceLink(row: ReferenceLink, post: CorrectedPost): ReferenceLink | undefined {
  const node = markedGraphNode(row.node as GraphReferences["node"], post);
  if (node === undefined) {
    return undefined;
  }
  if (post.mark.kind === "edited") {
    return { ...row, node };
  }
  const { name_tree: _tree, ...kept } = row;
  return { ...kept, name: "", node };
}

function markedGraphNode(
  node: GraphReferences["node"],
  post: CorrectedPost
): GraphReferences["node"] | undefined {
  const ofPost =
    node.kind === "block"
      ? node.id.startsWith(post.blockNodes)
      : node.kind === post.kind && node.id === post.id;
  if (!ofPost) {
    return undefined;
  }
  if (post.mark.kind === "edited") {
    return { ...node, edited_at: editedAfter(node.edited_at, post.mark.at) };
  }
  const { deleted_by: _by, pin, text, text_tree: _tree, ...kept } = node;
  const marked = {
    ...kept,
    ...deletionMarks(post.mark.deletion),
    ...(text === undefined ? {} : { text: "" }),
  };
  if (pin === undefined) {
    return marked;
  }
  const { text_tree: _pinTree, ...pinKept } = pin;
  return { ...marked, pin: { ...pinKept, text: "" } };
}

export function markedNamesRead(
  answer: ReferenceTargetsAnswer | undefined,
  names: (address: string) => boolean,
  mark: PostMark
): ReferenceTargetsAnswer | undefined {
  const targets = markEach(answer?.targets, (target) =>
    target.ambiguous === true || target.gone || !names(target.ref)
      ? undefined
      : mark.kind === "edited"
        ? { ...target, edited_at: editedAfter(target.edited_at, mark.at) }
        : deletedTarget(target, mark.deletion)
  );
  return answer === undefined || targets === undefined ? undefined : { ...answer, targets };
}

function deletedTarget(target: ReferenceTarget, deleted: PostDeletion): ReferenceTarget {
  const { deleted_by: _by, name_tree: _name, text_tree: _tree, ...kept } = target;
  return {
    ...kept,
    ...deletionMarks(deleted),
    gone: target.kind === "block",
    name: "",
  };
}
