import type { CommentWithTrees } from "./types";

const COMMENT_PAGE_ROWS = 200;

interface CommentRows {
  readonly items: readonly CommentWithTrees[] | null;
  readonly total: number;
}

// Each page starts with the last row of the page before it, so a row that a write moved across a
// page's edge between two reads shows as two pages that do not meet.
export async function everyComment(
  readPage: (page: { limit: number; offset: number }) => Promise<CommentRows>
): Promise<CommentWithTrees[]> {
  for (let attempt = 0; attempt < 3; attempt += 1) {
    const first = await readPage({ limit: COMMENT_PAGE_ROWS, offset: 0 });
    const offsets: number[] = [];
    for (
      let offset = COMMENT_PAGE_ROWS - 1;
      offset + 1 < first.total;
      offset += COMMENT_PAGE_ROWS - 1
    ) {
      offsets.push(offset);
    }
    const later = await Promise.all(
      offsets.map((offset) => readPage({ limit: COMMENT_PAGE_ROWS, offset }))
    );
    const pages = [first, ...later].map((page) => page.items ?? []);
    const meet = later.every((_, index) => {
      const before = pages[index]?.at(-1);
      return before !== undefined && before.id === pages[index + 1]?.[0]?.id;
    });
    if (meet) return [...new Map(pages.flat().map((comment) => [comment.id, comment])).values()];
  }
  throw new Error("The comments kept changing while they were read. Try again.");
}
