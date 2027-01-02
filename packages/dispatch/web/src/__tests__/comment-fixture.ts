import type {
  AgentConversationRead,
  Comment,
  CommentThreadPage,
  CommentWithTrees,
  MessageRead,
  MessageThreadPage,
  MessageWithTrees,
} from "@legion/contracts";
import type {
  CommentReadV2,
  CommentWithTrees as CommentWithTreesV2,
  PageOfCommentThreadLogItemV2,
} from "@legion/contracts/dispatch-api-v2";

import type { AgentCommentRow } from "../api/read-shapes";
import type { CommentRead } from "../api/types";
import { rootOf } from "../features/conversation/conversation-model";
import { compareTimestamps } from "../lib/timestamps";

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
    ...(isRoot && target !== null ? { addressed_to: target } : {}),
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
      ...(attempt.first_tried_at === undefined ? {} : { first_tried_at: attempt.first_tried_at }),
      reply_id: attempt.reply_id,
      resolve_error: null,
      session_id: attempt.session_id,
      state: attempt.state,
      ...(attempt.stopped_at === undefined ? {} : { stopped_at: attempt.stopped_at }),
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
    moved: true,
    suggestion: null,
    turn: null,
  };
}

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

export function movedThreads(threads: readonly MessageRead[]): CommentWithTrees[] {
  return threads.flatMap((read) => [
    movedMessage(read.message),
    ...(read.replies ?? []).map((reply) => movedMessage(reply, read.message)),
  ]);
}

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

const inAnswer = (comment: CommentWithTrees): CommentWithTreesV2 => ({
  ...comment,
  deliveries: comment.deliveries as CommentWithTreesV2["deliveries"],
});

export const commentAnswer = ({ comment, replies }: CommentRead): CommentReadV2 => ({
  ...inAnswer(comment),
  replies: replies?.map(inAnswer) ?? null,
});

export function commentThreadsAnswer({
  remaining,
  threads,
}: CommentThreadPage): PageOfCommentThreadLogItemV2 {
  const items = (threads ?? []).map(({ last_activity_at, ...thread }) => ({
    ...commentAnswer(thread),
    last_activity_at,
  }));
  return { items, limit: items.length, offset: 0, total: items.length + remaining };
}
