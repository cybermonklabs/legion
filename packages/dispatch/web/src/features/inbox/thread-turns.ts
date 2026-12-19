import type { ReactNode } from "react";

import type { Actor, CommentWithTrees, DisplayTree, MessageWithTrees } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { rootOf } from "../conversation/conversation-model";
import { type PostDeletion, postDeletion } from "../refs/post-marks";

/** One displayed post, independent of the thread's route and renderer. */
export interface ThreadTurn {
  readonly id: string;
  readonly author: Actor;
  readonly body: string;
  readonly created_at: string;
  readonly kind: "comment" | "message";
  readonly issue: string | null;
  readonly deleted: PostDeletion | null;
  readonly edited: string | null;
  readonly tree?: DisplayTree;
  readonly note?: ReactNode;
}

export function commentTurn(comment: CommentWithTrees): ThreadTurn {
  return {
    author: comment.author,
    body: comment.body,
    created_at: comment.created_at,
    deleted: postDeletion(comment),
    edited: comment.edited_at,
    id: comment.id,
    issue: comment.issue_key,
    kind: "comment",
    tree: comment.body_tree,
  };
}

/** The comment thread `threadId` among `comments`, an owner's whole list: its root as the list
 *  holds it, undefined where the list holds none, for what a caller reads of the comment itself;
 *  and its replies' turns - every comment of the root's thread at any depth (`rootOf`) - in the
 *  order they were made, by id where two share an instant. The Inbox's thread (`ThreadBody.tsx`)
 *  and its reads ahead of the thread's code (`ThreadBodyReads.tsx`) read the thread by this. */
export function commentThreadTurns(
  comments: readonly CommentWithTrees[],
  threadId: string
): { readonly replies: ThreadTurn[]; readonly root: CommentWithTrees | undefined } {
  const byId = new Map(comments.map((comment) => [comment.id, comment]));
  const replies = comments
    .filter((comment) => comment.id !== threadId && rootOf(byId, comment).id === threadId)
    .sort(
      (left, right) =>
        compareTimestamps(left.created_at, right.created_at) || left.id.localeCompare(right.id)
    )
    .map(commentTurn);
  return { replies, root: byId.get(threadId) };
}

export function messageTurn(message: MessageWithTrees, note?: ReactNode): ThreadTurn {
  return {
    author: message.author,
    body: message.body,
    created_at: message.created_at,
    deleted: postDeletion(message),
    edited: message.edited_at,
    id: message.id,
    issue: message.issue_key,
    kind: "message",
    tree: message.body_tree,
    ...(note === undefined ? {} : { note }),
  };
}
