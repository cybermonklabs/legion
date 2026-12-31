import type { CommentWithTrees } from "./types";

const COMMENT_PAGE_ROWS = 200;
const ROWS_SHARED_WITH_PAGE_BEFORE = 1;
const COMMENT_PAGE_STEP = COMMENT_PAGE_ROWS - ROWS_SHARED_WITH_PAGE_BEFORE;

interface CommentRows {
  readonly items: readonly CommentWithTrees[] | null;
  readonly total: number;
}

export async function everyComment(
  readPage: (page: { limit: number; offset: number }) => Promise<CommentRows>
): Promise<CommentWithTrees[]> {
  for (let attempt = 0; attempt < 3; attempt += 1) {
    const first = await readPage({ limit: COMMENT_PAGE_ROWS, offset: 0 });
    const offsets: number[] = [];
    for (
      let offset = COMMENT_PAGE_STEP;
      offset + ROWS_SHARED_WITH_PAGE_BEFORE < first.total;
      offset += COMMENT_PAGE_STEP
    ) {
      offsets.push(offset);
    }
    const later = await Promise.all(
      offsets.map((offset) => readPage({ limit: COMMENT_PAGE_ROWS, offset }))
    );
    const pages = [first, ...later].map((page) => page.items ?? []);
    const meet = later.every((_, index) => {
      const shared = pages[index]?.at(-1);
      return shared !== undefined && shared.id === pages[index + 1]?.[0]?.id;
    });
    if (meet) return [...new Map(pages.flat().map((comment) => [comment.id, comment])).values()];
  }
  throw new Error("The comments kept changing while they were read. Try again.");
}
