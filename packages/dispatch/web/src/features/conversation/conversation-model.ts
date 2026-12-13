import type {
  AskRead,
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

/** Stored delivery rows include `pending`; `answeredWithError` is read off the row the same way
 *  a receipt's is (`DeliveryOutcome`). The route table carries the mode and the state as plain
 *  strings, and a row reads them as the closed lists every surface draws them from. */
export type CommentDeliveryAttempt = Omit<CommentDelivery, "delivery" | "state"> & {
  readonly answeredWithError: boolean;
  readonly delivery: MessageDeliveryMode;
  readonly state: DeliveryOutcome["state"];
};

/** Which conversations the reader asked for. Closed is an answered or resolved ask, a comment
 *  thread somebody resolved or whose suggestion was accepted or rejected, or a phase handoff,
 *  which is a finished record from the moment it is written; a message thread is never closed,
 *  so it is listed under All and under Open. */
export type ConversationFilter = "all" | "closed" | "open";

interface ConversationBase {
  /** `ask:<id>`, `comment:<id>`, `message:<id>` or `handoff:<id>`: the card's `data-turn`, the
   *  id its pin is stored under (`features/issue/pins.ts`), and the tie-break that makes the
   *  order total. */
  readonly id: string;
  /** The conversation's newest activity: its root, its newest reply, and for an ask its answer
   *  and its resolution. An edit is not activity and never moves a card. */
  readonly at: string;
  readonly closed: boolean;
}

/** One card of the Conversation: an ask with its replies and its answer, a comment thread with
 *  its replies, a message thread, targeted or not, or one version of a phase handoff. Each is
 *  built from the issue's own entity list, so a conversation older than any window of the event
 *  log is listed like every other. */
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
      /** The first reply a session sent: the card reads "Answered by" that session. */
      readonly answer?: MessageWithTrees;
    })
  | (ConversationBase & {
      readonly kind: "handoff";
      /** The record without its body: the card fetches the body when the reader expands it. */
      readonly handoff: HandoffSummary;
    });

/** A message thread's card: the two kinds that render a root message, its deliveries and its
 *  replies. */
export type MessageConversation = Extract<Conversation, { kind: "message" | "targeted-message" }>;

export interface ConversationInput {
  readonly asks: readonly IssueAskThreadRow[];
  readonly comments: readonly CommentWithTrees[];
  readonly messages: readonly MessageRead[];
  /** Every phase handoff of the issue, each version its own entry. */
  readonly handoffs: readonly HandoffSummary[];
}

export function commentDeliveries(
  deliveries: readonly CommentDelivery[]
): CommentDeliveryAttempt[] {
  return deliveries.map((row) => ({
    ...row,
    answeredWithError: rowAnsweredWithError(row),
    // The card's own default for a mode it is handed none of is Send; Dispatch writes no mode
    // outside the closed list.
    delivery: deliveryMode(row.delivery) ?? "steer",
    state: deliveryOutcomeState(row.state),
  }));
}

/** Whether a comment thread is done with: resolved, or its suggestion accepted or rejected. */
function isClosedComment(comment: CommentWithTrees): boolean {
  return comment.resolved || (comment.suggestion !== null && comment.suggestion.accepted !== null);
}

/** The later of two moments, ignoring a moment the record does not carry. */
function newest(at: string, candidate: string | null | undefined): string {
  if (candidate === null || candidate === undefined || candidate === "") {
    return at;
  }
  return compareTimestamps(candidate, at) > 0 ? candidate : at;
}

/** Whether a conversation whose newest activity is `at` is unread: that activity is at or after
 *  `unreadFrom`, the moment of the first event the reader has not read. */
export function isUnread(at: string, unreadFrom: string | undefined): boolean {
  return unreadFrom !== undefined && compareTimestamps(at, unreadFrom) >= 0;
}

/** The comment at the top of `comment`'s reply chain: the first with no `reply_to`, or the last
 *  one present when a parent is missing. A cyclic chain stops at the first repeated comment. */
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

/** The thread an ask's card in the Conversation starts from: the row's own thread, which the
 *  issue's asks read with their threads carries (`issueAskThreadsQuery`), so a page of asks makes
 *  no per-ask thread read. The tab's ask card (`ConversationTurns`) and what reads its cards'
 *  reads ahead of its code (`ConversationTabReads`) both hand the card this. */
export function askTurnThread(ask: IssueAskThreadRow): AskRead {
  return { ask, ...ask.thread };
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

/** The comment threads among `comments`, in the order `comments` first names each: one per root
 *  comment, including a root nobody has replied to, with every comment whose chain of `reply_to`
 *  leads to it, oldest first, and the newest of their creation times (`at`). A comment under an
 *  ask is in no thread, and neither is a chain that reaches no root. */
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

/** One card per comment thread (`commentThreads`). A comment under an ask belongs to that ask's
 *  card, which renders the exchange itself. */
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

/** One card per root message, targeted or not: a targeted root keeps its delivery card, with
 *  its replies beneath it, rather than becoming a second turn. */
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

/** One card per handoff version. Nobody replies to a handoff and no later write changes it, so
 *  its activity is its own `created_at` and it is closed from the start. */
function handoffConversation(handoff: HandoffSummary): Conversation {
  return {
    at: handoff.created_at,
    closed: true,
    handoff,
    id: conversationItemId("handoff", handoff.id),
    kind: "handoff",
  };
}

/** One labelled row of an expanded handoff: a top-level field of its body, or one entry of its
 *  `proof` list. */
export interface HandoffField {
  /** The top-level field the row comes from: its own name, or `proof` for a proof entry. */
  readonly field: string;
  /** The field's name, or `proof <n>` for the nth proof entry, counted from 1. */
  readonly label: string;
  /** Where the server keeps the reading of this row's text in the handoff's `field_trees`: the
   *  JSON Pointer (RFC 6901) of the text in the body - `/summary` for a field, `/proof/0` for the
   *  first proof entry - so a field named `proof.0` and that entry never share a key. */
  readonly path: string;
  readonly text: string;
  /** What `text` is: words the session wrote (`prose`), which the renderer draws; indented JSON
   *  (`json`, an array or an object); or a number, a boolean or null as its JSON text
   *  (`value`). */
  readonly shape: "json" | "prose" | "value";
}

/** A value as a row shows it: a string as itself, an array or an object as indented JSON, and a
 *  number, a boolean or null as its JSON text. */
function handoffValue(value: unknown): Pick<HandoffField, "shape" | "text"> {
  if (typeof value === "string") {
    return { shape: "prose", text: value };
  }
  if (value !== null && typeof value === "object") {
    return { shape: "json", text: JSON.stringify(value, null, 2) };
  }
  return { shape: "value", text: JSON.stringify(value) };
}

/** The JSON Pointer (RFC 6901) token of an object's key: `~` written `~0` and `/` written `~1`,
 *  the escapes the server's pointer to the same key uses (`handoffRead`). */
function pointerToken(key: string): string {
  return key.replaceAll("~", "~0").replaceAll("/", "~1");
}

/** The rows a handoff's body expands to, in the order its session wrote the fields, with a
 *  `proof` list split into one row per entry. Undefined when the body is not a JSON object,
 *  which the card then shows as the raw text it is. */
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

/**
 * The issue's conversations, newest activity first. Each of the four reads returns the issue's
 * whole set, so the list is complete however old a conversation is; ties break on the card's own
 * id, so the order is total and nothing shuffles between renders.
 */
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
  return conversations.sort(
    (left, right) => compareTimestamps(right.at, left.at) || left.id.localeCompare(right.id)
  );
}

/** Whether two lists hold the same objects in the same places; two nulls do. */
export function sameObjects<T>(left: readonly T[] | null, right: readonly T[] | null): boolean {
  if (left === right) return true;
  if (left === null || right === null || left.length !== right.length) return false;
  return left.every((item, index) => item === right[index]);
}

/**
 * Whether a card drawn from `left` draws the same as one drawn from `right`: the same object, or
 * the same kind, id, activity and bucket, over the same records - each the object its read holds,
 * which the reads keep while a record stays as it was (TanStack's structural sharing, and the
 * Conversation's comment pages' by id, `shareCommentsById`). `buildConversations` builds a new
 * conversation for every card each time any read changes; this lets a card over unchanged records
 * skip drawing again. A card's unread mark reads the tab's boundary itself (`useUnread`), so a
 * moved read mark draws the marks again and no card.
 */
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

/** Every message `messages` holds, replies with their roots, and every comment of `comments`, by
 *  id, each as it stands - deleted by its author, or standing: the replies a composer's host lists
 *  (`ListedReplies`), whatever a filter, a fold or a Clear shows of them, since the host's own
 *  controls reach the Reply of each. */
export function listedReplies(
  messages: readonly MessageRead[],
  comments: readonly ({ readonly id: string } & DeletablePost)[] = []
): ListedReplies {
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

/** Whether `conversation` belongs in the bucket `filter` names: an ask is closed once it is
 *  answered, resolved or retracted, a comment thread once it is resolved or its suggestion is
 *  decided, a handoff always is, and a message thread never is. A predicate rather than a list
 *  pass, so a caller that also keeps conversations of its own (the Conversation's threads held
 *  in hand) walks the list once and keeps its order. */
export function matchesFilter(conversation: Conversation, filter: ConversationFilter): boolean {
  return filter === "all" || conversation.closed === (filter === "closed");
}

/** Where a deep link lands: the conversation that holds the item, and the reply inside it when
 *  the link names a reply rather than the root. */
export interface ConversationFocus {
  readonly id: string;
  readonly replyId?: string;
}

/**
 * The conversation an item id belongs to. A reply under an ask resolves to that ask - found among
 * the ask's own replies, which the asks read carries and the Conversation's paged comments read
 * does not, or among `comments` where a flat list holds it - a reply in a thread to its root, and
 * a handoff id to that version's card, read off the issue's own lists, so no per-item fetch can
 * tell the tab anything these do not.
 */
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
