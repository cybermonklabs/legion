import { expect, test } from "bun:test";
import { everyRow } from "./every-row";

function pagesOf(rows: readonly number[], limit: number, total = rows.length) {
  const offsets: number[] = [];
  return {
    offsets,
    read: async (offset: number) => {
      offsets.push(offset);
      return { items: rows.slice(offset, offset + limit), total };
    },
  };
}

test("reads each page once and answers every row in order", async () => {
  const rows = Array.from({ length: 5 }, (_, index) => index);
  const pages = pagesOf(rows, 2);
  expect(await everyRow(pages.read)).toEqual(rows);
  expect(pages.offsets).toEqual([0, 2, 4]);
});

test("reads an empty list once, where the server answers null for no rows", async () => {
  expect(await everyRow(async () => ({ items: null, total: 0 }))).toEqual([]);
});

test("refuses a list that ends before its total", async () => {
  await expect(everyRow(pagesOf([1, 2, 3], 2, 4).read)).rejects.toThrow(
    "the list ended after 3 of its 4 rows"
  );
});
