import { expect, test } from "bun:test";
import { everyRow, WHOLE_LIST_PAGE } from "./whole-list";

interface Row {
  readonly id: string;
}

const named = (from: number, count: number): Row[] =>
  Array.from({ length: count }, (_, index) => ({ id: `row-${from + index}` }));

const idOf = (row: Row) => row.id;
const KEPT_CHANGING = "The rows kept changing. Read them again.";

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

  expect(await everyRow(readPage, idOf, KEPT_CHANGING)).toEqual(rows);
  expect(offsets).toEqual([0, WHOLE_LIST_PAGE - 1, 2 * WHOLE_LIST_PAGE - 2]);
});

test("an empty list, answered as null items, is one read", async () => {
  let reads = 0;
  const readPage = async () => {
    reads += 1;
    return { items: null, total: 0 };
  };

  expect(await everyRow<Row>(readPage, idOf, KEPT_CHANGING)).toEqual([]);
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

    expect(await everyRow(readPage, idOf, KEPT_CHANGING)).toEqual(after);
    expect(offsets).toEqual(TWO_READINGS);
  }
);

test("a row of the first page that leaves as one joins at the end hides no row at the page's edge", async () => {
  const listed = named(0, WHOLE_LIST_PAGE + 36);
  const answered = named(100, 1);
  const stayed = listed.filter(({ id }) => id !== answered[0]?.id);
  const { offsets, readPage } = served(listed, [...stayed, added]);

  const read = await everyRow(readPage, idOf, KEPT_CHANGING);

  expect(read.slice(0, -1)).toEqual(stayed);
  expect(read).toContainEqual({ id: `row-${WHOLE_LIST_PAGE}` });
  expect(offsets).toEqual(TWO_READINGS);
});

test.each([
  ["one more than the rows of its only page", 5, 1],
  ["one fewer than the rows of its only page", 5, -1],
  ["one more than the rows of its two pages", WHOLE_LIST_PAGE + 2, 1],
  ["one fewer than the rows of its two pages", WHOLE_LIST_PAGE + 2, -1],
])("a list that counts %s is read again, and is no failure", async (_count, count, apart) => {
  const rows = named(0, count);
  let readings = 0;
  const readPage = async ({ limit, offset }: { limit: number; offset: number }) => {
    if (offset === 0) readings += 1;
    return {
      items: rows.slice(offset, offset + limit),
      total: readings === 1 ? count + apart : count,
    };
  };

  expect(await everyRow(readPage, idOf, KEPT_CHANGING)).toEqual(rows);
  expect(readings).toBe(2);
});

test("a list that changes during each of three readings is an error in the caller's words, not a short list", async () => {
  let pages = 0;
  const readPage = async ({ limit, offset }: { limit: number; offset: number }) => {
    pages += 1;
    const total = WHOLE_LIST_PAGE + 1 + pages;
    return { items: named(offset, Math.min(limit, total - offset)), total };
  };

  await expect(everyRow(readPage, idOf, KEPT_CHANGING)).rejects.toThrow(KEPT_CHANGING);
  expect(pages).toBe(6);
});

test.each([[null], [{}], [{ items: [] }], [{ items: "none", total: 0 }], [[]]])(
  "an answer that is no page is an error: %j",
  async (answer) => {
    await expect(everyRow<Row>(async () => answer as never, idOf, KEPT_CHANGING)).rejects.toThrow(
      "Dispatch returned an invalid list."
    );
  }
);
