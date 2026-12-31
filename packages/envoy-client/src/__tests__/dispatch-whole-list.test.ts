import { expect, test } from "bun:test";
import { everyRow, WHOLE_LIST_PAGE } from "../whole-list";

interface Row {
  readonly id: string;
}

const named = (from: number, count: number): Row[] =>
  Array.from({ length: count }, (_, index) => ({ id: `row-${from + index}` }));

const idOf = (row: Row) => row.id;

function served(...lists: readonly (readonly Row[])[]) {
  const offsets: number[] = [];
  return {
    offsets,
    readPage: async ({ limit, offset }: { limit: number; offset: number }) => {
      const list = lists[Math.min(offsets.length, lists.length - 1)] ?? [];
      offsets.push(offset);
      return {
        items: list.slice(offset, offset + limit),
        limit,
        offset,
        total: list.length,
      };
    },
  };
}

const TWO_READINGS = [0, WHOLE_LIST_PAGE - 1, 0, WHOLE_LIST_PAGE - 1];

test("a list longer than two pages is read to its end, each page from the last row of the one before", async () => {
  const rows = named(0, 2 * WHOLE_LIST_PAGE + 1);
  const { offsets, readPage } = served(rows);

  expect(await everyRow(readPage, idOf)).toEqual(rows);
  expect(offsets).toEqual([0, WHOLE_LIST_PAGE - 1, 2 * WHOLE_LIST_PAGE - 2]);
});

test("an empty list, answered as null items, is one read", async () => {
  let reads = 0;
  const readPage = async () => {
    reads += 1;
    return { items: null, total: 0 };
  };

  expect(await everyRow<Row>(readPage, idOf)).toEqual([]);
  expect(reads).toBe(1);
});

const before = named(0, WHOLE_LIST_PAGE + 2);
const added = { id: "row-new" };

test.each([
  ["a row leaves", before.slice(1)],
  ["a row leaves and one joins before it", [added, ...before.slice(0, -1)]],
  ["a row leaves and one joins at the end", [...before.slice(1), added]],
  ["the first and the last row change places", [before.at(-1), ...before.slice(1, -1), before[0]]],
  ["a row joins at the end", [...before, added]],
] as [string, Row[]][])(
  "the reading starts again when, between two pages, %s",
  async (_change, after) => {
    const { offsets, readPage } = served(before, after);

    expect(await everyRow(readPage, idOf)).toEqual(after);
    expect(offsets).toEqual(TWO_READINGS);
  }
);

test("a list that changes during each of three readings is an error, not a short list", async () => {
  let pages = 0;
  const readPage = async ({ limit, offset }: { limit: number; offset: number }) => {
    pages += 1;
    const total = WHOLE_LIST_PAGE + 1 + pages;
    return { items: named(offset, Math.min(limit, total - offset)), total };
  };

  await expect(everyRow(readPage, idOf)).rejects.toThrow(
    "The list kept changing while it was read. Run the command again."
  );
  expect(pages).toBe(6);
});

test.each([[null], [{}], [{ items: [] }], [{ items: "none", total: 0 }], [[]]])(
  "an answer that is no page is an error: %j",
  async (answer) => {
    await expect(everyRow<Row>(async () => answer as never, idOf)).rejects.toThrow(
      "Dispatch returned an invalid list."
    );
  }
);
