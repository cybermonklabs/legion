import { useMemo, useRef } from "react";
import type {
  CommentDelivery,
  CommentWithTrees,
  HandoffSummary,
  IssueAskThreadRow,
  MessageDeliveryMode,
  MessageRead,
  MessageWithTrees,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { conversationItemId } from "../issue/pins";

import { type DeletablePost, postDeletion } from "../refs/post-marks";
import type { ListedReplies, ListedReply } from "./composer-model";
import {
  type DeliveryOutcome,
  deliveryMode,
  deliveryOutcomeState,
  rowAnsweredWithError,
} from "./delivery";

export type CommentDeliveryAttempt = Omit<CommentDelivery, "delivery" | "state"> & {
  readonly answeredWithError: boolean;
  readonly delivery: MessageDeliveryMode;
  readonly state: DeliveryOutcome["state"];
};

export type ConversationFilter = "all" | "closed" | "open";

interface ConversationBase {
  readonly id: string;
  readonly at: string;
  readonly closed: boolean;
}

export type Conversation =
  | (ConversationBase & { readonly kind: "ask"; readonly ask: IssueAskThreadRow })
  | (ConversationBase & {
      readonly kind: "comment";
      readonly root: CommentWithTrees;
      readonly replies: readonly CommentWithTrees[];
    })
  | (ConversationBase & {
      readonly kind: "message";
      readonly root: MessageWithTrees;
      readonly replies: readonly MessageWithTrees[];
    })
  | (ConversationBase & {
      readonly kind: "targeted-message";
      readonly root: MessageWithTrees;
      readonly replies: readonly MessageWithTrees[];
      readonly answer?: MessageWithTrees;
    })
  | (ConversationBase & {
      readonly kind: "handoff";
      readonly handoff: HandoffSummary;
    });

export type MessageConversation = Extract<Conversation, { kind: "message" | "targeted-message" }>;

export interface ConversationInput {
  readonly asks: readonly IssueAskThreadRow[];
  readonly comments: readonly CommentWithTrees[];
  readonly messages: readonly MessageRead[];
  readonly handoffs: readonly HandoffSummary[];
}

export function commentDeliveries(
  deliveries: readonly CommentDelivery[]
): CommentDeliveryAttempt[] {
  return deliveries.map((row) => ({
    ...row,
    answeredWithError: rowAnsweredWithError(row),
    delivery: deliveryMode(row.delivery) ?? "steer",
    state: deliveryOutcomeState(row.state),
  }));
}

function isClosedComment(comment: CommentWithTrees): boolean {
  return comment.resolved || (comment.suggestion !== null && comment.suggestion.accepted !== null);
}

function newest(at: string, candidate: string | null | undefined): string {
  if (candidate === null || candidate === undefined || candidate === "") {
    return at;
  }
  return compareTimestamps(candidate, at) > 0 ? candidate : at;
}

export function isUnread(at: string, unreadFrom: string | undefined): boolean {
  return unreadFrom !== undefined && compareTimestamps(at, unreadFrom) >= 0;
}

export function rootOf(
  byId: ReadonlyMap<string, CommentWithTrees>,
  comment: CommentWithTrees
): CommentWithTrees {
  const visited = new Set<string>();
  let root = comment;
  while (root.reply_to !== null && !visited.has(root.id)) {
    visited.add(root.id);
    const parent = byId.get(root.reply_to);
    if (parent === undefined) {
      break;
    }
    root = parent;
  }
  return root;
}

function askConversation(ask: IssueAskThreadRow): Conversation {
  let at = ask.created_at;
  for (const reply of ask.thread.replies ?? []) {
    at = newest(at, reply.created_at);
  }
  at = newest(at, ask.last_reply?.created_at);
  at = newest(at, ask.answer?.at);
  at = newest(at, ask.resolution?.at);
  return {
    ask,
    at,
    closed: ask.state !== "open",
    id: conversationItemId("ask", ask.id),
    kind: "ask",
  };
}

export function commentThreads(
  comments: readonly CommentWithTrees[]
): { at: string; replies: CommentWithTrees[]; root: CommentWithTrees }[] {
  const byId = new Map(comments.map((comment) => [comment.id, comment]));
  const threads = new Map<string, { replies: CommentWithTrees[]; root: CommentWithTrees }>();
  for (const comment of comments) {
    if (comment.ask_id !== null) {
      continue;
    }
    const root = rootOf(byId, comment);
    if (root.reply_to !== null || root.ask_id !== null) {
      continue;
    }
    const thread = threads.get(root.id) ?? { replies: [], root };
    if (comment.id !== root.id) {
      thread.replies.push(comment);
    }
    threads.set(root.id, thread);
  }
  return [...threads.values()].map(({ replies, root }) => {
    replies.sort(
      (left, right) =>
        compareTimestamps(left.created_at, right.created_at) || left.id.localeCompare(right.id)
    );
    let at = root.created_at;
    for (const reply of replies) {
      at = newest(at, reply.created_at);
    }
    return { at, replies, root };
  });
}

function commentConversations(comments: readonly CommentWithTrees[]): Conversation[] {
  return commentThreads(comments).map(({ at, replies, root }) => ({
    at,
    closed: isClosedComment(root),
    id: conversationItemId("comment", root.id),
    kind: "comment" as const,
    replies,
    root,
  }));
}

function messageConversation(read: MessageRead): Conversation {
  const replies = [...(read.replies ?? [])].sort(
    (left, right) =>
      compareTimestamps(left.created_at, right.created_at) || left.id.localeCompare(right.id)
  );
  let at = read.message.created_at;
  for (const reply of replies) {
    at = newest(at, reply.created_at);
  }
  const base = {
    at,
    closed: false,
    id: conversationItemId("message", read.message.id),
    replies,
    root: read.message,
  };
  if (read.message.target === null) {
    return { ...base, kind: "message" };
  }
  const answer = replies.find((reply) => reply.author.kind === "session");
  return { ...base, kind: "targeted-message", ...(answer === undefined ? {} : { answer }) };
}

function handoffConversation(handoff: HandoffSummary): Conversation {
  return {
    at: handoff.created_at,
    closed: true,
    handoff,
    id: conversationItemId("handoff", handoff.id),
    kind: "handoff",
  };
}

export interface HandoffField {
  readonly field: string;
  readonly label: string;
  readonly path: string;
  readonly text: string;
  readonly shape: "json" | "prose" | "value";
}

function handoffValue(value: unknown): Pick<HandoffField, "shape" | "text"> {
  if (typeof value === "string") {
    return { shape: "prose", text: value };
  }
  if (value !== null && typeof value === "object") {
    return { shape: "json", text: JSON.stringify(value, null, 2) };
  }
  return { shape: "value", text: JSON.stringify(value) };
}

function pointerToken(key: string): string {
  return key.replaceAll("~", "~0").replaceAll("/", "~1");
}

export function handoffFields(body: string): HandoffField[] | undefined {
  let parsed: unknown;
  try {
    parsed = JSON.parse(body);
  } catch {
    return undefined;
  }
  if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) {
    return undefined;
  }
  return Object.entries(parsed).flatMap(([field, value]): HandoffField[] =>
    field === "proof" && Array.isArray(value)
      ? value.map((entry, index) => ({
          field,
          label: `proof ${index + 1}`,
          path: `/proof/${index}`,
          ...handoffValue(entry),
        }))
      : [{ field, label: field, path: `/${pointerToken(field)}`, ...handoffValue(value) }]
  );
}

export type ConversationPosition = Pick<ConversationBase, "at" | "id">;

export function compareConversationPositions(
  left: ConversationPosition,
  right: ConversationPosition
) {
  return compareTimestamps(right.at, left.at) || left.id.localeCompare(right.id);
}

export function buildConversations({
  asks,
  comments,
  messages,
  handoffs,
}: ConversationInput): Conversation[] {
  const conversations = [
    ...asks.map(askConversation),
    ...commentConversations(comments),
    ...messages.map(messageConversation),
    ...handoffs.map(handoffConversation),
  ];
  return conversations.sort(compareConversationPositions);
}

export function sameObjects<T>(left: readonly T[] | null, right: readonly T[] | null): boolean {
  if (left === right) return true;
  if (left === null || right === null || left.length !== right.length) return false;
  return left.every((item, index) => item === right[index]);
}

export function sameConversation(left: Conversation, right: Conversation): boolean {
  if (left === right) return true;
  if (
    left.kind !== right.kind ||
    left.id !== right.id ||
    left.at !== right.at ||
    left.closed !== right.closed
  ) {
    return false;
  }
  switch (left.kind) {
    case "ask":
      return right.kind === "ask" && left.ask === right.ask;
    case "handoff":
      return right.kind === "handoff" && left.handoff === right.handoff;
    case "comment":
      return (
        right.kind === "comment" &&
        left.root === right.root &&
        sameObjects(left.replies, right.replies)
      );
    case "message":
      return (
        right.kind === "message" &&
        left.root === right.root &&
        sameObjects(left.replies, right.replies)
      );
    case "targeted-message":
      return (
        right.kind === "targeted-message" &&
        left.root === right.root &&
        left.answer === right.answer &&
        sameObjects(left.replies, right.replies)
      );
  }
}

export function listedReplies(
  messages: readonly MessageRead[],
  comments: readonly ({ readonly id: string } & DeletablePost)[] = []
): Map<string, ListedReply> {
  const listed = new Map<string, ListedReply>();
  const list = (post: { readonly id: string } & DeletablePost) =>
    listed.set(post.id, postDeletion(post) === null ? "standing" : "deleted");
  for (const comment of comments) list(comment);
  for (const { message, replies } of messages) {
    list(message);
    for (const reply of replies ?? []) list(reply);
  }
  return listed;
}

class RepliesTheReadsHold extends Map<string, ListedReply> {
  readonly #unconfirmed: ReadonlySet<string>;

  constructor(listed: ListedReplies, unconfirmed: ReadonlySet<string>) {
    super(listed);
    this.#unconfirmed = unconfirmed;
  }

  override get(id: string): ListedReply | undefined {
    const held = super.get(id);
    if (held !== undefined || this.#unconfirmed.has(id)) return held;
    return this.has(id) ? held : "standing";
  }
}

export function useListedReplies(
  issueKey: string,
  messages: readonly MessageRead[] | undefined,
  comments: readonly ({ readonly id: string } & DeletablePost)[],
  stale: ReadonlySet<string> = new Set()
): ListedReplies {
  const listed = useMemo(() => listedReplies(messages ?? [], comments), [comments, messages]);
  const deleted = useRef({ ids: new Set<string>(), issueKey });
  if (deleted.current.issueKey !== issueKey) {
    deleted.current = { ids: new Set<string>(), issueKey };
  }
  const kept = deleted.current.ids;
  return useMemo(() => {
    for (const [id, state] of listed) {
      if (state === "deleted") kept.add(id);
    }
    const held = new RepliesTheReadsHold(listed, stale);
    for (const id of stale) {
      if (!kept.has(id)) held.delete(id);
    }
    for (const id of kept) held.set(id, "deleted");
    return held;
  }, [kept, listed, stale]);
}

export function matchesFilter(conversation: Conversation, filter: ConversationFilter): boolean {
  return filter === "all" || conversation.closed === (filter === "closed");
}

export interface ConversationFocus {
  readonly id: string;
  readonly replyId?: string;
}

export function focusConversation(
  itemId: string | undefined,
  { asks, comments, handoffs, messages }: ConversationInput
): ConversationFocus | undefined {
  if (itemId === undefined) {
    return undefined;
  }
  if (asks.some((ask) => ask.id === itemId)) {
    return { id: conversationItemId("ask", itemId) };
  }
  const askOfReply = asks.find((ask) =>
    (ask.thread.replies ?? []).some((reply) => reply.id === itemId)
  );
  if (askOfReply !== undefined) {
    return { id: conversationItemId("ask", askOfReply.id), replyId: itemId };
  }
  const comment = comments.find((row) => row.id === itemId);
  if (comment !== undefined) {
    if (comment.ask_id !== null) {
      return { id: conversationItemId("ask", comment.ask_id), replyId: comment.id };
    }
    const root = rootOf(new Map(comments.map((row) => [row.id, row])), comment);
    return root.id === comment.id
      ? { id: conversationItemId("comment", root.id) }
      : { id: conversationItemId("comment", root.id), replyId: comment.id };
  }
  for (const { message, replies } of messages) {
    if (message.id === itemId) {
      return { id: conversationItemId("message", message.id) };
    }
    if ((replies ?? []).some((reply) => reply.id === itemId)) {
      return { id: conversationItemId("message", message.id), replyId: itemId };
    }
  }
  if (handoffs.some((handoff) => handoff.id === itemId)) {
    return { id: conversationItemId("handoff", itemId) };
  }
  return undefined;
}
