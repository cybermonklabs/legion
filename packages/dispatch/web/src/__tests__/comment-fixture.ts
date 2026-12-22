import type {
  AgentCommentRow,
  AgentConversationRead,
  CommentThreadPage,
  MessageThreadPage,
} from "@legion/contracts";

import type { Comment, CommentWithTrees, MessageRead, MessageWithTrees } from "../api/types";
import { rootOf } from "../features/conversation/conversation-model";
import { compareTimestamps } from "../lib/timestamps";

/**
 * The fields the server writes on every comment that a fixture has no value of its own for: the
 * empty mention and delivery arrays it serializes on each one, the two marks a comment carries
 * once its author corrected it (`deleted_at`, `deleted_by`), and the five a comment carries
 * only when it is something more than a comment on an issue - the comment a reply answers
 * (`answers`), the block of it (`reply_block`), the project document a comment of a document
 * with no issue belongs to (`artifact_id`, which the comment's own anchor does not fill), and the
 * session and the broadcast of a post of a direct conversation (`direct_session_id`,
 * `broadcast_id`).
 *
 * Spread it over a fixture, not under it, when the fixture sets one of them itself.
 */
export function commentDeliveryFields(): Pick<
  Comment,
  | "answers"
  | "artifact_id"
  | "broadcast_id"
  | "deleted_at"
  | "deleted_by"
  | "deliveries"
  | "direct_session_id"
  | "mentions"
  | "reply_block"
> {
  return {
    answers: null,
    artifact_id: null,
    broadcast_id: null,
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    direct_session_id: null,
    mentions: [],
    reply_block: null,
  };
}

/**
 * `comments` as one page of the paged comments route answers them, every thread on it (`before`
 * null, nothing remaining): each comment that answers no comment and no ask, with every comment
 * whose chain of `reply_to` leads to it, oldest first, the newest activity - its newest
 * `created_at` - first, as the route orders them. A comment on an ask is in no thread: the
 * route leaves it to the asks read.
 */
export function commentThreadPage(comments: readonly Comment[]): CommentThreadPage {
  const byId = new Map(comments.map((row) => [row.id, row]));
  const threads = new Map<string, { comment: Comment; replies: Comment[] }>();
  for (const row of comments) {
    if (row.ask_id !== null) continue;
    const root = rootOf(byId, row);
    if (root.reply_to !== null || root.ask_id !== null) continue;
    const thread = threads.get(root.id) ?? { comment: root, replies: [] };
    if (row.id !== root.id) thread.replies.push(row);
    threads.set(root.id, thread);
  }
  const rows = [...threads.values()].map(({ comment, replies }) => {
    replies.sort(
      (left, right) =>
        compareTimestamps(left.created_at, right.created_at) || left.id.localeCompare(right.id)
    );
    const lastActivity = replies.reduce(
      (at, reply) => (compareTimestamps(reply.created_at, at) > 0 ? reply.created_at : at),
      comment.created_at
    );
    return { comment, last_activity_at: lastActivity, replies };
  });
  rows.sort(
    (left, right) =>
      compareTimestamps(right.last_activity_at, left.last_activity_at) ||
      right.comment.id.localeCompare(left.comment.id)
  );
  return { before: null, remaining: 0, threads: rows };
}

/**
 * A message as release 1 answers it among the comments, the comment with the same id: the
 * root's target is the root's one mention, a message to a session on no issue is a post of that
 * session's direct conversation (`direct_session_id`), a reply names the root in `reply_to` and
 * the message it answered in `answers`, and each delivery attempt names the root's target. For a
 * fixture captured from, or written for, the message routes of the build before release 1,
 * whose threads release 1's comment routes answer in this shape.
 */
export function movedMessage(
  message: MessageWithTrees,
  root: MessageWithTrees = message
): CommentWithTrees {
  const isRoot = message.id === root.id;
  const target = root.target;
  const firstMode = root.deliveries?.[0]?.delivery ?? "steer";
  const direct =
    root.issue_key === null && target?.startsWith("session:") === true
      ? target.slice("session:".length)
      : null;
  return {
    ...commentDeliveryFields(),
    anchor: null,
    answers: isRoot ? null : message.in_reply_to,
    ask_id: null,
    author: message.author,
    body: message.body,
    ...(message.body_tree === undefined ? {} : { body_tree: message.body_tree }),
    broadcast_id: message.broadcast_id,
    created_at: message.created_at,
    deleted_at: message.deleted_at,
    deleted_by: message.deleted_by,
    direct_session_id: direct,
    deliveries: (message.deliveries ?? []).map((attempt) => ({
      ...(attempt.accepted_as === null ? {} : { accepted_as: attempt.accepted_as }),
      ...(attempt.accepted_at === null ? {} : { accepted_at: attempt.accepted_at }),
      attempt: attempt.attempt,
      comment_id: message.id,
      created_at: attempt.created_at,
      delivery: attempt.delivery,
      duplicate: attempt.duplicate,
      envelope_id: attempt.envelope_id,
      error: attempt.error,
      reply_id: attempt.reply_id,
      resolve_error: null,
      session_id: attempt.session_id,
      state: attempt.state,
      target: target ?? "",
      ...(attempt.withdrawn_at == null ? {} : { withdrawn_at: attempt.withdrawn_at }),
    })),
    edited_at: message.edited_at,
    id: message.id,
    issue_key: message.issue_key,
    mentions: isRoot && target !== null ? [{ delivery: firstMode, session_id: null, target }] : [],
    reply_block: message.reply_block,
    reply_to: isRoot ? null : root.id,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

/** A captured page of message threads as release 1's comment pages answer the same threads, each
 *  message the comment with its id (`movedMessage`). */
export function movedThreadPage(page: MessageThreadPage): CommentThreadPage {
  return {
    before: page.before,
    remaining: page.remaining,
    threads: (page.threads ?? []).map((row) => ({
      comment: movedMessage(row.message),
      last_activity_at: row.last_activity_at,
      replies: (row.replies ?? []).map((reply) => movedMessage(reply, row.message)),
    })),
  };
}

/** Message threads as release 1's comment list of the issue holds them: each root, then its
 *  replies, each the comment with its id (`movedMessage`). */
export function movedThreads(threads: readonly MessageRead[]): CommentWithTrees[] {
  return threads.flatMap((read) => [
    movedMessage(read.message),
    ...(read.replies ?? []).map((reply) => movedMessage(reply, read.message)),
  ]);
}

/** A session's conversation as release 1's `GET /agents/{id}/comments` answers it, from the
 *  message read the build before it answered (`listAgentMessages`): the root post with its own
 *  fields at top level and each reply under it, each message the comment with its id
 *  (`movedMessage`), its send key kept. */
export function agentRow(read: AgentConversationRead): AgentCommentRow {
  const root = read.message;
  return {
    ...movedMessage(root),
    replies: (read.replies ?? []).map((reply) => ({
      ...movedMessage(reply, root),
      ...(reply.send_request_key === undefined ? {} : { send_request_key: reply.send_request_key }),
    })),
    ...(root.send_request_key === undefined ? {} : { send_request_key: root.send_request_key }),
    unread: read.unread ?? false,
  };
}
