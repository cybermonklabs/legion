import { expect, test } from "bun:test";
import { everyLinkedRow, everyRow, WHOLE_LIST_PAGE } from "./whole-list";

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

test("a row that joins between the count and the rows of a full page is not lost", async () => {
  const counted = named(0, WHOLE_LIST_PAGE);
  const joined = [added, ...counted];
  const offsets: number[] = [];
  const readPage = async ({ limit, offset }: { limit: number; offset: number }) => {
    offsets.push(offset);
    const { length: total } = offsets.length === 1 ? counted : joined;
    return { items: joined.slice(offset, offset + limit), total };
  };

  expect(await everyRow(readPage, idOf, KEPT_CHANGING)).toEqual(joined);
  expect(offsets).toEqual(TWO_READINGS);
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

test("a list whose pages name the next one is read by those addresses until a page names none", async () => {
  const pages: Record<string, { items: Row[] | null; next: string | null }> = {
    "/rows?limit=2": { items: named(0, 2), next: "/rows?limit=2&page_token=a" },
    "/rows?limit=2&page_token=a": { items: named(2, 2), next: "/rows?limit=2&page_token=b" },
    "/rows?limit=2&page_token=b": { items: named(4, 1), next: null },
  };
  const read: string[] = [];

  const rows = await everyLinkedRow("/rows?limit=2", async (address) => {
    read.push(address);
    return pages[address] ?? { items: null, next: null };
  });

  expect(rows).toEqual(named(0, 5));
  expect(read).toEqual(Object.keys(pages));
});
