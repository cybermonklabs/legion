import type { CommentThreadPage } from "@legion/contracts";

import type { CommentRead, CommentWithTrees } from "./types";

type CommentThreadAnswer = CommentWithTrees & { readonly replies: CommentWithTrees[] | null };

interface CommentThreadsAnswer {
  readonly items: readonly (CommentThreadAnswer & { readonly last_activity_at: string })[] | null;
  readonly total: number;
}

export function commentRead({ replies, ...comment }: CommentThreadAnswer): CommentRead {
  return { comment, replies };
}

export function commentThreadPage({ items, total }: CommentThreadsAnswer): CommentThreadPage {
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
