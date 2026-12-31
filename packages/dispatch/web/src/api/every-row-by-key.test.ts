import { expect, test } from "bun:test";

import { everyRow, WHOLE_LIST_PAGE } from "./every-row-by-key";

interface Row {
  readonly id: string;
}

const named = (from: number, count: number): Row[] =>
  Array.from({ length: count }, (_, index) => ({ id: `row-${from + index}` }));

function served(lists: readonly (readonly Row[])[]) {
  const offsets: number[] = [];
  return {
    offsets,
    readPage: async ({ limit, offset }: { limit: number; offset: number }) => {
      const list = lists[Math.min(offsets.length, lists.length - 1)] ?? [];
      offsets.push(offset);
      return { items: list.slice(offset, offset + limit), limit, offset, total: list.length };
    },
  };
}

const idOf = (row: Row) => row.id;

test("a list longer than a page is read to its end, in the route's order", async () => {
  const rows = named(0, 2 * WHOLE_LIST_PAGE + 1);
  const { offsets, readPage } = served([rows]);

  expect(await everyRow(readPage, idOf)).toEqual(rows);
  expect(offsets).toEqual([0, WHOLE_LIST_PAGE - 1, 2 * WHOLE_LIST_PAGE - 2]);
});

test("a full last page is followed by one more read, so a row written between the count and the rows of a page is not lost", async () => {
  const before = named(1, WHOLE_LIST_PAGE);
  const after = [{ id: "row-new" }, ...before];
  const offsets: number[] = [];
  const readPage = async ({ limit, offset }: { limit: number; offset: number }) => {
    offsets.push(offset);
    const total = offsets.length === 1 ? before.length : after.length;
    return { items: after.slice(offset, offset + limit), total };
  };

  expect(await everyRow(readPage, idOf)).toEqual(after);
  expect(offsets).toEqual([0, WHOLE_LIST_PAGE - 1, 0, WHOLE_LIST_PAGE - 1]);
});

test("an empty list, answered as no items, is one read", async () => {
  let reads = 0;
  const readPage = async () => {
    reads += 1;
    return { items: null, total: 0 };
  };

  expect(await everyRow<Row>(readPage, idOf)).toEqual([]);
  expect(reads).toBe(1);
});

test("a row that leaves between two pages makes the read begin again, so no row is missed", async () => {
  const before = named(0, WHOLE_LIST_PAGE + 2);
  const after = before.slice(1);
  const { offsets, readPage } = served([before, after]);

  expect(await everyRow(readPage, idOf)).toEqual(after);
  expect(offsets).toEqual([0, WHOLE_LIST_PAGE - 1, 0, WHOLE_LIST_PAGE - 1]);
});

test("a row that a later page repeats makes the read begin again", async () => {
  const before = named(0, WHOLE_LIST_PAGE + 2);
  const joinedAsAnotherLeft = [{ id: "row-new" }, ...before.slice(0, -1)];
  const { offsets, readPage } = served([before, joinedAsAnotherLeft]);

  expect(await everyRow(readPage, idOf)).toEqual(joinedAsAnotherLeft);
  expect(offsets).toEqual([0, WHOLE_LIST_PAGE - 1, 0, WHOLE_LIST_PAGE - 1]);
});

test("a row that joins at the end as another leaves makes the read begin again", async () => {
  const before = named(0, WHOLE_LIST_PAGE + 1);
  const joinedAsAnotherLeft = [...before.slice(1), { id: "row-new" }];
  const { offsets, readPage } = served([before, joinedAsAnotherLeft]);

  expect(await everyRow(readPage, idOf)).toEqual(joinedAsAnotherLeft);
  expect(offsets).toEqual([0, WHOLE_LIST_PAGE - 1, 0, WHOLE_LIST_PAGE - 1]);
});

test("two rows that change places between two pages make the read begin again", async () => {
  const before = named(0, WHOLE_LIST_PAGE + 1);
  const swapped = [before[WHOLE_LIST_PAGE] as Row, ...before.slice(1, -1), before[0] as Row];
  const { offsets, readPage } = served([before, swapped]);

  expect(await everyRow(readPage, idOf)).toEqual(swapped);
  expect(offsets).toEqual([0, WHOLE_LIST_PAGE - 1, 0, WHOLE_LIST_PAGE - 1]);
});

test("a list that changes under every read is refused, not shown short", async () => {
  let page = 0;
  const readPage = async ({ limit, offset }: { limit: number; offset: number }) => {
    page += 1;
    const total = WHOLE_LIST_PAGE + 1 + page;
    return { items: named(offset, Math.min(limit, total - offset)), total };
  };

  await expect(everyRow(readPage, idOf)).rejects.toThrow("Try again");
  expect(page).toBe(6);
});
