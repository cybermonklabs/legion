import type { CommentRead, MessageRead } from "@legion/contracts";
import type { CommentReadV2, MessageThreadV2 } from "@legion/contracts/dispatch-api-v2";
import { commentOf } from "./comment-forms";

export function commentReadOf({
  replies,
  blocks: _blocks,
  suggestion_decision: _decision,
  ...comment
}: CommentReadV2): CommentRead {
  return {
    comment: commentOf(comment),
    replies: replies?.map(commentOf) ?? null,
  };
}

export function messageReadOf({
  replies,
  ...message
}: MessageThreadV2): MessageRead {
  return { message, replies };
}

export function namedMessage(thread: MessageRead, id: string): MessageRead | undefined {
  const compact = (text: string) => text.replaceAll("-", "").toLowerCase();
  const isNamed = (post: { readonly id: string }) => compact(post.id).startsWith(compact(id));
  if (isNamed(thread.message)) return thread;
  const posts = thread.replies ?? [];
  const message = posts.find(isNamed);
  if (message === undefined) return undefined;
  const parents = new Map(posts.map((post) => [post.id, post.in_reply_to]));
  const isUnder = (post: (typeof posts)[number]): boolean => {
    let parent = post.in_reply_to;
    while (parent !== null && parent !== message.id) parent = parents.get(parent) ?? null;
    return parent === message.id;
  };
  return { message, replies: posts.filter(isUnder) };
}
