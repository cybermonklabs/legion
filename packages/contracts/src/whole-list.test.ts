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

interface Placed extends Row {
  readonly place: number;
}

const at = (id: string, place: number): Placed => ({ id, place });

function linked(...lists: readonly (readonly Placed[])[]) {
  const asked: (string | undefined)[] = [];
  return {
    asked,
    readPage: async (next: string | undefined) => {
      const list = lists[Math.min(asked.length, lists.length - 1)] ?? [];
      asked.push(next);
      const behind = list.filter(({ place }) => next === undefined || place > Number(next));
      const items = behind.slice(0, 2);
      return {
        items,
        total: list.length,
        next: behind.length > items.length ? String(items.at(-1)?.place) : null,
      };
    },
  };
}

test("a linked list is read to its end, each page from the address that the one before names", async () => {
  const rows = [at("a", 1), at("b", 2), at("c", 3), at("d", 4), at("e", 5)];
  const { asked, readPage } = linked(rows);

  expect(await everyLinkedRow(readPage, idOf, KEPT_CHANGING)).toEqual(rows);
  expect(asked).toEqual([undefined, "2", "4"]);
});

const linkedBefore = [at("a", 1), at("b", 2), at("c", 3)];

test.each([
  ["a row joins the part that was read", [at("d", 0), ...linkedBefore]],
  ["a row that was read moves to the end", [at("b", 2), at("c", 3), at("a", 4)]],
  ["an unread row moves to the part that was read", [at("c", 0), at("a", 1), at("b", 2)]],
  ["a row that was read and an unread one change places", [at("c", 1), at("b", 2), at("a", 3)]],
] as [string, Placed[]][])(
  "the reading of a linked list starts again when, between two pages, %s",
  async (_change, after) => {
    const { asked, readPage } = linked(linkedBefore, after);

    expect(await everyLinkedRow(readPage, idOf, KEPT_CHANGING)).toEqual(after);
    expect(asked.slice(0, 3)).toEqual([undefined, "2", undefined]);
  }
);

test.each([
  ["repeats its rows on each page", ["a", "b"]],
  ["names a next page that holds nothing", []],
] as [string, string[]][])(
  "a linked list that %s is an error in the caller's words after three readings",
  async (_what, ids) => {
    let pages = 0;
    const readPage = async () => {
      pages += 1;
      return { items: ids.map((id) => ({ id })), total: ids.length, next: "more" };
    };

    await expect(everyLinkedRow<Row>(readPage, idOf, KEPT_CHANGING)).rejects.toThrow(KEPT_CHANGING);
    expect(pages).toBe(6);
  }
);
