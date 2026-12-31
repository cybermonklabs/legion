import { everyRow, type MovingList, pageSlots, type RowsPage } from "./every-row";
import type { CommentWithTrees } from "./types";

const COMMENT_PAGE_ROWS = 200;

const COMMENTS: MovingList<CommentWithTrees> = {
  keyOf: ({ id }) => id,
  meets: (last, first) => last.id === first.id,
  noun: "comments",
  slot: pageSlots(),
  totalsMustHold: false,
};

export function everyComment(
  readPage: (page: { limit: number; offset: number }) => Promise<RowsPage<CommentWithTrees>>
): Promise<CommentWithTrees[]> {
  return everyRow((offset) => readPage({ limit: COMMENT_PAGE_ROWS, offset }), COMMENTS);
}
