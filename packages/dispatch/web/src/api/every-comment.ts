import type { CommentWithTrees } from "./types";
import { type PageRequest, wholeList } from "./whole-list";

interface CommentPage {
  readonly items: readonly CommentWithTrees[] | null;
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
  readPage: (page: PageRequest) => Promise<CommentPage>,
  signal?: AbortSignal
): Promise<CommentWithTrees[]> {
  return (await wholeCommentList(readPage, signal)).rows;
}
