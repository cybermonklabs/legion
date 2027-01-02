import type { CommentThreadPage } from "@legion/contracts";
import type {
  CommentReadV2,
  PageOfCommentThreadLogItemV2,
} from "@legion/contracts/dispatch-api-v2";

import type { CommentRead } from "./types";

export function commentRead({ replies, ...comment }: CommentReadV2): CommentRead {
  return { comment, replies };
}

export function commentThreadPage({
  items,
  total,
}: PageOfCommentThreadLogItemV2): CommentThreadPage {
  const threads = (items ?? []).map(({ last_activity_at, ...thread }) => ({
    ...commentRead(thread),
    last_activity_at,
  }));
  const remaining = total - threads.length;
  const last = threads.at(-1);
  return {
    before:
      last === undefined || remaining <= 0 ? null : `${last.last_activity_at},${last.comment.id}`,
    remaining,
    threads,
  };
}
