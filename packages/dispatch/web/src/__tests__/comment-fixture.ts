import type { CommentThreadPage } from "@legion/contracts";

import type { Comment } from "../api/types";
import { rootOf } from "../features/conversation/conversation-model";
import { compareTimestamps } from "../lib/timestamps";

export function commentDeliveryFields(): Pick<
  Comment,
  | "answers"
  | "artifact_id"
  | "deleted_at"
  | "deleted_by"
  | "deliveries"
  | "mentions"
  | "reply_block"
> {
  return {
    answers: null,
    artifact_id: null,
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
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
