import { expect, test } from "bun:test";

import { everyComment } from "./comment-pages";
import type { CommentWithTrees } from "./types";

const ids = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, index) => `comment-${from + index}`);

function commentList(count: number) {
  const list = { asked: [] as number[], rows: ids(1, count) };
  return {
    list,
    async readPage({ limit, offset }: { limit: number; offset: number }) {
      list.asked.push(offset);
      const items = list.rows
        .slice(offset, offset + limit)
        .map((id) => ({ id }) as CommentWithTrees);
      return { items, total: list.rows.length };
    },
  };
}

const idsOf = (comments: readonly CommentWithTrees[]) => comments.map(({ id }) => id);

test.each([
  [0, [0]],
  [1, [0]],
  [199, [0]],
  [200, [0, 199]],
  [201, [0, 199]],
  [399, [0, 199, 398]],
  [400, [0, 199, 398]],
  [995, [0, 199, 398, 597, 796]],
  [1000, [0, 199, 398, 597, 796, 995]],
])(
  "a list of %i comments comes back whole and in order from the pages at %j",
  async (count, offsets) => {
    const { list, readPage } = commentList(count);
    expect(idsOf(await everyComment(readPage))).toEqual(ids(1, count));
    expect(list.asked).toEqual(offsets);
  }
);

test("a comment deleted between two pages is read around: no comment is lost or doubled", async () => {
  const { list, readPage } = commentList(450);
  const comments = await everyComment((page) => {
    if (list.asked.length === 1) list.rows.splice(20, 1);
    return readPage(page);
  });
  expect(idsOf(comments)).toEqual(ids(1, 450).filter((id) => id !== "comment-21"));
  expect(list.asked).toEqual([0, 199, 398, 0, 199, 398]);
});

test("a comment written after the first page starts no second walk", async () => {
  const { list, readPage } = commentList(300);
  const comments = await everyComment((page) => {
    if (list.asked.length === 1) list.rows.push("comment-301");
    return readPage(page);
  });
  expect(idsOf(comments)).toEqual(ids(1, 301));
  expect(list.asked).toEqual([0, 199]);
});

test("a list whose pages never meet is refused, not answered with a hole", async () => {
  const { list, readPage } = commentList(450);
  const walk = everyComment((page) => {
    if (page.offset === 199) list.rows.shift();
    return readPage(page);
  });
  await expect(walk).rejects.toThrow();
  expect(list.asked).toHaveLength(9);
});

test("a refused page refuses the whole read, and no page past the four already asked is read", async () => {
  const { list, readPage } = commentList(2000);
  const refused = new Error("the page was refused");
  const walk = everyComment((page) =>
    page.offset === 199 ? Promise.reject(refused) : readPage(page)
  );
  await expect(walk).rejects.toBe(refused);
  expect(list.asked).toEqual([0, 398, 597, 796]);
});
