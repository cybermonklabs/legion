import { everyRow, type PagedList, pageSlots, type RowsPage } from "./every-row";
import type { CommentWithTrees } from "./types";

const COMMENT_PAGE_ROWS = 200;

const COMMENTS: PagedList<CommentWithTrees> = {
  ifItKeepsMoving: { error: "The comments kept changing while they were read. Try again." },
  keyOf: ({ id }) => id,
  slot: pageSlots(),
};

export function everyComment(
  readPage: (page: { limit: number; offset: number }) => Promise<RowsPage<CommentWithTrees>>
): Promise<CommentWithTrees[]> {
  return everyRow((offset) => readPage({ limit: COMMENT_PAGE_ROWS, offset }), COMMENTS);
}
