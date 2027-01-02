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

const START = "start";

function linked(...readings: readonly Readonly<Record<string, object>>[]) {
  const asked: string[] = [];
  let reading = -1;
  const read = async (address: string) => {
    if (address === START) reading += 1;
    asked.push(address);
    return readings[Math.min(reading, readings.length - 1)]?.[address] as {
      items: Row[];
      total: number;
    };
  };
  return {
    asked,
    everyRow: () =>
      everyRow(
        ({ offset }) => read(offset === 0 ? START : `offset=${offset}`),
        idOf,
        KEPT_CHANGING,
        read
      ),
  };
}

const firstPage = named(0, WHOLE_LIST_PAGE);
const lastRow = named(WHOLE_LIST_PAGE, 1);
const byOffset = {
  items: [...firstPage.slice(-1), ...lastRow],
  total: WHOLE_LIST_PAGE + 1,
};

test("a list that names its next page is read by those addresses until one names none, whatever its total says", async () => {
  const { asked, everyRow: read } = linked({
    [START]: { items: firstPage, next: "/list?page_token=a", total: 900 },
    "/list?page_token=a": { items: lastRow, next: "/list?page_token=b", total: 3 },
    "/list?page_token=b": { items: null, next: null, total: 0 },
  });

  expect(await read()).toEqual([...firstPage, ...lastRow]);
  expect(asked).toEqual([START, "/list?page_token=a", "/list?page_token=b"]);
});

test("a full page that names no next page is the whole list in one read", async () => {
  const { asked, everyRow: read } = linked({
    [START]: { items: firstPage, next: null, total: WHOLE_LIST_PAGE },
  });

  expect(await read()).toEqual(firstPage);
  expect(asked).toEqual([START]);
});

test.each([
  ["its own address", { a: { items: lastRow, next: "a", total: 2 } }],
  [
    "the address of an earlier page",
    {
      a: { items: lastRow, next: "b", total: 2 },
      b: { items: named(900, 1), next: "a", total: 2 },
    },
  ],
  [
    "a new address each time and brings no new row",
    {
      a: { items: lastRow, next: "b", total: 2 },
      b: { items: lastRow, next: "c", total: 2 },
      c: { items: lastRow, next: null, total: 2 },
    },
  ],
  ["a next page that is no address", { a: { items: lastRow, next: 7, total: 2 } }],
] as [string, Record<string, object>][])(
  "a page that names %s is an error, not a short list",
  async (_named, pages) => {
    const { everyRow: read } = linked({
      [START]: { items: firstPage, next: "a", total: 2 },
      ...pages,
    });

    await expect(read()).rejects.toThrow("Dispatch returned an invalid list.");
  }
);

test("the reading starts again when the server learns or forgets to name the next page between two pages", async () => {
  const whole = [...firstPage, ...lastRow];
  const names = {
    [START]: { items: firstPage, next: "a", total: 201 },
    a: { items: lastRow, next: null, total: 201 },
  };
  const counts = { [START]: { items: firstPage, total: 201 }, "offset=199": byOffset };

  const learns = linked({ ...counts, "offset=199": { ...byOffset, next: null } }, names);
  expect(await learns.everyRow()).toEqual(whole);
  expect(learns.asked).toEqual([START, "offset=199", START, "a"]);

  const forgets = linked({ ...names, a: { items: lastRow, total: 201 } }, counts);
  expect(await forgets.everyRow()).toEqual(whole);
  expect(forgets.asked).toEqual([START, "a", START, "offset=199"]);
});

test("a reader that sends no address reads by offset, also where the list names its next page", async () => {
  const rows = named(0, WHOLE_LIST_PAGE + 1);
  const { offsets, readPage } = served(rows);
  const naming = async (page: { limit: number; offset: number }) => ({
    ...(await readPage(page)),
    next: "/list?page_token=a",
  });

  expect(await everyRow(naming, idOf, KEPT_CHANGING)).toEqual(rows);
  expect(offsets).toEqual([0, WHOLE_LIST_PAGE - 1]);
});

test.each([[null], [{}], [{ items: [] }], [{ items: "none", total: 0 }], [[]]])(
  "an answer that is no page is an error: %j",
  async (answer) => {
    await expect(everyRow<Row>(async () => answer as never, idOf, KEPT_CHANGING)).rejects.toThrow(
      "Dispatch returned an invalid list."
    );
  }
);
