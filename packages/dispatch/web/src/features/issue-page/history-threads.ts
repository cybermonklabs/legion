import type {
  Actor,
  Ask,
  Comment,
  CommentWithTrees,
  DisplayTree,
  IssueDetails,
  MessageRead,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { pathToTarget } from "./address-target";
import { historyIds, issueAsks } from "./agents-only";
import { comparePlaces } from "./history-place";
import type { AddressTarget } from "./issue-address";
import type { TreeNode } from "./issue-tree";

/**
 * The threads the history in the panel holds (`agents-only.ts`), as its entries, and where an
 * address naming one of their turns lands: the turn, and its nearest node the outline draws.
 *
 * Pure: it holds no page words, makes no read and draws nothing, and at run time it imports no
 * model module and nothing of Threads, so the reads the shell starts before the page's code arrives
 * (`OutlineFrontierReads`) read these rules as the page does: the outline's fallback
 * (`address-fallback.ts`'s `useAddressFallback`), which `slots/body.tsx` lands the outline on and
 * Details opens its history at, and the history's model (`history-model.ts`'s `buildHistory`).
 */

/** The reads of the issue's conversation the tree's turns come from, as the page holds them:
 *  each undefined until it has answered. */
export interface ConversationReads {
  readonly asks: readonly Pick<Ask, "id" | "kind">[] | undefined;
  readonly comments:
    | readonly Pick<Comment, "anchor" | "answers" | "ask_id" | "author" | "id" | "reply_to">[]
    | undefined;
  readonly messages: readonly MessageRead[] | undefined;
}

/** Where an address naming a turn of a thread the history holds lands (`historyLanding`): the
 *  turn's `id`, and `ancestor`, the chain down to the turn's nearest node the tree holds
 *  (`agentsOnlyAncestor`), the issue alone where it holds none. */
export interface HistoryLanding {
  readonly ancestor: readonly TreeNode[];
  readonly id: string;
}

/**
 * Where `target` lands where it names a turn of a thread the history holds, which the outline
 * leaves out on purpose (`historyItem`): on the turn's nearest node the whole tree `root` holds.
 * Undefined for every other target, and while the reads that tell are not in. The asks that tell
 * a question from an approval request are the issue's open asks and the asks read (`issueAsks`),
 * as the outline draws its questions from them, so no turn is in both the outline and the
 * history or in neither.
 */
export function historyLanding(
  root: TreeNode,
  target: AddressTarget | undefined,
  { asks, comments, messages }: ConversationReads,
  openAsks: IssueDetails["open_asks"]
): HistoryLanding | undefined {
  const id = historyItem(target, comments, messages, issueAsks(openAsks, asks));
  return id === undefined
    ? undefined
    : { ancestor: agentsOnlyAncestor(root, id, comments, messages), id };
}

/**
 * The id `target` names where it is a turn of a thread the panel's history holds, which the page
 * opens in that history rather than in the outline: a message of a thread the Legion daemon
 * began, a person's reply in it included, or a comment of a thread tied to no text that no person
 * wrote in (`agents-only.ts`). Undefined for every other target, and while the reads that tell
 * are not in. `asks` is the asks read, which tells a reply under a question the outline draws
 * from one under an approval request, which it does not; a caller that has not read the asks
 * passes `undefined`, and a reply under any ask is then the outline's.
 */
export function historyItem(
  target: AddressTarget | undefined,
  comments:
    | readonly Pick<Comment, "anchor" | "ask_id" | "author" | "id" | "reply_to">[]
    | undefined,
  messages: readonly MessageRead[] | undefined,
  asks: readonly Pick<Ask, "id" | "kind">[] | undefined
): string | undefined {
  if (target?.kind !== "item") return undefined;
  return historyIds(comments, messages, asks).has(target.id) ? target.id : undefined;
}

/**
 * The chain from the issue down to the nearest node the tree `root` holds above `id`, a turn of
 * a thread the panel's history holds (`historyItem`), which the outline draws no node for: the
 * entry the turn was written under - the comment its write answered (`answers`, else the head of
 * its thread, `reply_to`), the ask it replies under (`ask_id`), the message it answers
 * (`in_reply_to`) - where the tree holds it, else that entry's own, as `outline-core.ts`'s
 * `addTurns` places each turn. Where the tree holds none of them - the head of such a thread
 * sits under the issue, and an approval request is no node (`addAsks`) - it is the issue alone.
 */
function agentsOnlyAncestor(
  root: TreeNode,
  id: string,
  comments: readonly Pick<Comment, "answers" | "ask_id" | "id" | "reply_to">[] | undefined,
  messages: readonly MessageRead[] | undefined
): readonly TreeNode[] {
  const under = new Map<string, string | null>();
  for (const comment of comments ?? []) {
    under.set(comment.id, comment.answers ?? comment.reply_to ?? comment.ask_id);
  }
  for (const thread of messages ?? []) {
    for (const message of [thread.message, ...(thread.replies ?? [])]) {
      under.set(message.id, message.in_reply_to);
    }
  }
  // Each entry is walked once, so reads whose entries answer each other end at the issue.
  const walked = new Set([id]);
  for (let above = under.get(id); typeof above === "string"; above = under.get(above)) {
    if (walked.has(above)) break;
    walked.add(above);
    const chain = pathToTarget(root, { id: above, kind: "item" });
    if (chain !== undefined) return chain;
  }
  return [root];
}

/** One turn of a thread the history holds (`agents-only.ts`), with the marks of a post its author
 *  corrected: when its author last edited it, and its deletion, which stands in place of its
 *  words (`post-marks.ts`). */
export interface HistoryTurn {
  readonly at: string;
  readonly author: Actor;
  readonly body: string;
  readonly bodyTree?: DisplayTree;
  readonly deleted: PostDeletion | null;
  readonly editedAt: string | null;
  readonly id: string;
  readonly kind: "comment" | "message";
}

/** One thread the history holds, as its entry (`historyThreads`): its first turn, `root`, and
 *  its replies. It stands at its first turn's time, at place 0 of the log (`history-place.ts`),
 *  as the log the history reads holds no event that writes a post. */
export interface HistoryThread {
  readonly kind: "thread";
  readonly id: string;
  readonly at: string;
  readonly author: Actor;
  readonly root: HistoryTurn;
  /** The thread's replies, oldest first. */
  readonly replies: readonly HistoryTurn[];
  readonly seq: number;
}

/** Each thread the history holds (`agents-only.ts`), its turns `ids` among `comments` and
 *  `messages`, as one entry at its first turn: every one that began inside what the log has read
 *  (`loadedFrom`, `history-model.ts`'s `HistoryInput.loadedFrom`), and every one where that is
 *  undefined. A comment under an ask names the ask (`ask_id`), where the server's climb to a
 *  thread's head stops, so the thread of an approval request is every comment naming it
 *  (`agents-only.ts`), whatever its `reply_to` says: one entry per ask, at its earliest comment,
 *  the rest its replies. */
export function historyThreads(
  comments: readonly (Comment & Pick<CommentWithTrees, "body_tree">)[] | undefined,
  messages: readonly MessageRead[] | undefined,
  ids: ReadonlySet<string>,
  loadedFrom: string | undefined
): HistoryThread[] {
  const threads: HistoryThread[] = [];
  const held = (comments ?? []).filter((comment) => ids.has(comment.id));
  const byAsk = new Map<string, typeof held>();
  for (const comment of held) {
    if (comment.ask_id === null) continue;
    const thread = byAsk.get(comment.ask_id);
    if (thread === undefined) byAsk.set(comment.ask_id, [comment]);
    else thread.push(comment);
  }
  for (const thread of byAsk.values()) {
    const [root, ...replies] = thread.sort((one, other) =>
      compareTimestamps(one.created_at, other.created_at)
    );
    if (root === undefined) continue;
    threads.push(threadEntry(commentTurn(root), replies.map(commentTurn)));
  }
  const unasked = held.filter((comment) => comment.ask_id === null);
  const repliesTo = new Map<string, typeof held>();
  for (const comment of unasked) {
    if (comment.reply_to === null) continue;
    const replies = repliesTo.get(comment.reply_to);
    if (replies === undefined) repliesTo.set(comment.reply_to, [comment]);
    else replies.push(comment);
  }
  for (const root of unasked) {
    if (root.reply_to !== null) continue;
    const replies = (repliesTo.get(root.id) ?? []).sort((one, other) =>
      compareTimestamps(one.created_at, other.created_at)
    );
    threads.push(threadEntry(commentTurn(root), replies.map(commentTurn)));
  }
  for (const thread of messages ?? []) {
    if (!ids.has(thread.message.id)) continue;
    threads.push(threadEntry(messageTurn(thread.message), (thread.replies ?? []).map(messageTurn)));
  }
  // A thread stands at its first turn's time (`threadEntry`), so one whose first turn is older
  // than every event read so far is left out whole, its replies too however recent, until the
  // page that reaches back to that turn is read: drawn before, it would stand among entries the
  // log has not read. The address of one of its turns reads the log on until it is in
  // (`IssueHistory.tsx`).
  return loadedFrom === undefined
    ? threads
    : threads.filter((thread) => compareTimestamps(thread.at, loadedFrom) >= 0);
}

/** Whether `thread` holds the turn `id`, as its root or as a reply. */
export function holdsTurn(thread: HistoryThread, id: string): boolean {
  return thread.root.id === id || thread.replies.some((reply) => reply.id === id);
}

/**
 * The threads the history draws at the address of its turn `id` (`historyLanding`), as far as the
 * conversation's reads tell: the thread that holds the turn, and every thread above it. The
 * history opens at that thread and draws every entry above it (`IssueHistory.tsx`'s `itemPlace`,
 * `historyDownTo`), and each of those threads began after it, so each is in once the log is read
 * back to it. What else the history draws - the events, runs and handoffs above that thread, and
 * the entries under it on its first page - comes from reads these are not. `asks` are the issue's
 * open asks and the asks read (`issueAsks`). None where the reads hold no such thread.
 */
export function historyThreadsDownTo(
  comments: readonly (Comment & Pick<CommentWithTrees, "body_tree">)[] | undefined,
  messages: readonly MessageRead[] | undefined,
  asks: readonly Pick<Ask, "id" | "kind">[],
  id: string
): HistoryThread[] {
  const threads = historyThreads(
    comments,
    messages,
    historyIds(comments, messages, asks),
    undefined
  );
  const addressed = threads.find((thread) => holdsTurn(thread, id));
  return addressed === undefined
    ? []
    : threads.filter((thread) => comparePlaces(thread, addressed) >= 0);
}

function threadEntry(root: HistoryTurn, replies: readonly HistoryTurn[]): HistoryThread {
  return {
    at: root.at,
    author: root.author,
    id: `thread:${root.id}`,
    kind: "thread",
    replies,
    root,
    seq: 0,
  };
}

function commentTurn(comment: Comment & Pick<CommentWithTrees, "body_tree">): HistoryTurn {
  return {
    at: comment.created_at,
    author: comment.author,
    body: comment.body,
    ...(comment.body_tree === undefined ? {} : { bodyTree: comment.body_tree }),
    deleted: postDeletion(comment),
    editedAt: comment.edited_at,
    id: comment.id,
    kind: "comment",
  };
}

function messageTurn(message: MessageRead["message"]): HistoryTurn {
  return {
    at: message.created_at,
    author: message.author,
    body: message.body,
    ...(message.body_tree === undefined ? {} : { bodyTree: message.body_tree }),
    deleted: postDeletion(message),
    editedAt: message.edited_at,
    id: message.id,
    kind: "message",
  };
}
