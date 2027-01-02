import type { CommentThreadPage } from "@legion/contracts";

import type { CommentRead, CommentWithTrees } from "./types";
import { type PageRequest, wholeList } from "./whole-list";

interface CommentPage {
  readonly items: readonly CommentWithTrees[] | null;
  readonly total: number;
}

type CommentThreadAnswer = CommentWithTrees & { readonly replies: CommentWithTrees[] | null };

interface CommentThreadsAnswer {
  readonly items: readonly (CommentThreadAnswer & { readonly last_activity_at: string })[] | null;
  readonly total: number;
}

const wholeCommentList = wholeList<CommentPage, CommentWithTrees>({
  keptChanging: "The comments kept changing while they were read. Try again.",
  keyOf: ({ id }) => id,
  limit: 5000,
  rowsJoinAtEnd: true,
  rowsOf: ({ items }) => items,
});

export async function everyComment(
  readPage: (page: PageRequest) => Promise<CommentPage>
): Promise<CommentWithTrees[]> {
  return (await wholeCommentList(readPage)).rows;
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
