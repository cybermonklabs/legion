import type { CommentRead, MessageRead } from "@legion/contracts";
import type { CommentReadV2, MessageThreadV2 } from "@legion/contracts/dispatch-api-v2";
import { commentOf } from "./comment-forms";

interface ReplacedSession {
  readonly replaced_session?: string;
}
export type MessageThreadAnswer = MessageThreadV2 & ReplacedSession;
export type CommentThreadAnswer = CommentReadV2 & ReplacedSession;

const replacedOf = (session: string | undefined) =>
  session === undefined ? {} : { replaced_session: session };

export function commentReadOf({
  replies,
  replaced_session: replaced,
  blocks: _blocks,
  suggestion_decision: _decision,
  ...comment
}: CommentThreadAnswer): CommentRead {
  return {
    comment: commentOf(comment),
    replies: replies?.map(commentOf) ?? null,
    ...replacedOf(replaced),
  };
}

export function messageReadOf({
  replies,
  replaced_session: replaced,
  ...message
}: MessageThreadAnswer): MessageRead {
  return { message, replies, ...replacedOf(replaced) };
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

export function leavesOut({ message, replies }: MessageRead, pointer: string): boolean {
  const members = pointer
    .replace(/^\/replies\/[^/]+/, "")
    .split("/")
    .slice(1);
  return [message, ...(replies ?? [])].some((post) => isWithout(post, members));
}

function isWithout(value: unknown, [member, ...deeper]: readonly string[]): boolean {
  if (typeof value !== "object" || value === null || member === undefined) return false;
  if (member === "*") return Object.values(value).some((item) => isWithout(item, deeper));
  const held: unknown = Reflect.get(value, member);
  return deeper.length === 0 ? held === undefined : isWithout(held, deeper);
}
