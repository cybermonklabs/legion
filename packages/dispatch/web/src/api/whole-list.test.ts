import { describe, expect, test } from "bun:test";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";

import { type PageRequest, pageSlots, wholeGrowingList, wholeList } from "./whole-list";

interface RowPage<Row> {
  readonly items: readonly Row[];
  readonly total: number;
}

interface PlacedRow {
  readonly id: number;
  readonly place: number;
  readonly title?: string;
}

const KEPT_CHANGING = "The rows kept changing while they were read. Try again.";

const numberRules = {
  keptChanging: KEPT_CHANGING,
  keyOf: String,
  limit: 10,
  rowsOf: ({ items }: RowPage<number>) => items,
};

const stayingNumbers = wholeList<RowPage<number>, number>({ ...numberRules, rowsMove: "never" });

const movingNumbers = wholeList<RowPage<number>, number>({
  ...numberRules,
  rowsMove: { mustEqual: "two walks" },
});

const placedRows = wholeList<RowPage<PlacedRow>, PlacedRow>({
  keptChanging: KEPT_CHANGING,
  keyOf: ({ id }) => String(id),
  limit: 10,
  rowsMove: { mustEqual: ({ place }) => [place] },
  rowsOf: ({ items }) => items,
});

const upTo = (count: number) => Array.from({ length: count }, (_, index) => index);

const placed = (count: number): PlacedRow[] => upTo(count).map((id) => ({ id, place: id }));

const inPlace = (rows: readonly PlacedRow[]) => [...rows].sort((a, b) => a.place - b.place);

const pageOf = <Row>(rows: readonly Row[], { limit, offset }: PageRequest): RowPage<Row> => ({
  items: rows.slice(offset, offset + limit),
  total: rows.length,
});

function served<Row>(
  stood: readonly Row[],
  change: (rows: readonly Row[], request: number) => readonly Row[] = (rows) => rows
) {
  let rows = stood;
  const asked: number[] = [];
  return {
    asked,
    readPage: async (page: PageRequest) => {
      asked.push(page.offset);
      const answer = pageOf(rows, page);
      rows = change(rows, asked.length);
      return answer;
    },
  };
}

const after =
  <Row>(request: number, change: (rows: readonly Row[]) => readonly Row[]) =>
  (rows: readonly Row[], answered: number) =>
    answered === request ? change(rows) : rows;

function heldPages(count: number) {
  const asked: number[] = [];
  const out: ReturnType<typeof Promise.withResolvers<void>>[] = [];
  let mostOut = 0;
  return {
    asked,
    out,
    mostOut: () => mostOut,
    async readPage(page: PageRequest) {
      const held = Promise.withResolvers<void>();
      asked.push(page.offset);
      out.push(held);
      mostOut = Math.max(mostOut, out.length);
      try {
        await held.promise;
      } finally {
        out.splice(out.indexOf(held), 1);
      }
      return pageOf(upTo(count), page);
    },
    async answerEach(read: Promise<unknown>) {
      let ended = false;
      const end = () => {
        ended = true;
      };
      read.then(end, end);
      await turnsUntil("the read and its pages to end", () => ended && out.length === 0, {
        each: () => out[0]?.resolve(),
      });
    },
  };
}

describe("a whole list", () => {
  test.each([
    [0, [0]],
    [1, [0]],
    [9, [0]],
    [10, [0, 9]],
    [11, [0, 9]],
    [19, [0, 9, 18]],
    [25, [0, 9, 18]],
  ])("of %i rows is read once, from pages that share a row", async (count, offsets) => {
    const { asked, readPage } = served(upTo(count));

    expect((await stayingNumbers(readPage)).rows).toEqual(upTo(count));
    expect(asked).toEqual(offsets);
  });

  test("holds each row that stays, and not the one that goes between two pages", async () => {
    const { readPage } = served(
      upTo(25),
      after(1, (rows) => rows.filter((row) => row !== 3))
    );

    expect((await stayingNumbers(readPage)).rows).toEqual([0, 1, 2, ...upTo(25).slice(4)]);
  });

  test("holds a row that comes in between the count and the rows of a full last page", async () => {
    let requests = 0;

    const { rows } = await stayingNumbers(async (page) => {
      requests += 1;
      return { ...pageOf(upTo(11), page), total: requests === 1 ? 10 : 11 };
    });

    expect(rows).toEqual(upTo(11));
  });

  test("holds a row that moves up past the pages already read while one of them goes", async () => {
    const { readPage } = served(
      placed(25),
      after(1, (rows) =>
        inPlace(
          rows
            .filter(({ id }) => id !== 3)
            .map((row) => (row.id === 22 ? { ...row, place: 1.5 } : row))
        )
      )
    );

    expect((await placedRows(readPage)).rows.map(({ id }) => id)).toEqual([
      0,
      1,
      22,
      2,
      ...upTo(22).slice(4),
      23,
      24,
    ]);
  });

  test("holds the row that is skipped when one moves down while one goes and one comes", async () => {
    const { readPage } = served(
      placed(25),
      after(1, (rows) =>
        inPlace([
          ...rows
            .filter(({ id }) => id !== 3)
            .map((row) => (row.id === 5 ? { ...row, place: 15.5 } : row)),
          { id: 25, place: 25 },
        ])
      )
    );

    expect((await placedRows(readPage)).rows.map(({ id }) => id)).toEqual([
      0,
      1,
      2,
      4,
      ...upTo(16).slice(6),
      5,
      ...upTo(26).slice(16),
    ]);
  });

  test("holds the row that is skipped when the shared row moves down while one goes and one comes", async () => {
    const { readPage } = served(
      placed(25),
      after(1, (rows) =>
        inPlace([
          ...rows
            .filter(({ id }) => id !== 3)
            .map((row) => (row.id === 9 ? { ...row, place: 10.5 } : row)),
          { id: 25, place: 25 },
        ])
      )
    );

    expect((await placedRows(readPage)).rows.map(({ id }) => id)).toEqual([
      0,
      1,
      2,
      ...upTo(9).slice(4),
      10,
      9,
      ...upTo(26).slice(11),
    ]);
  });

  test("gives the shared row as the later page holds it, in one walk", async () => {
    const { asked, readPage } = served(
      placed(25),
      after(1, (rows) => rows.map((row) => (row.id === 9 ? { ...row, title: "Renamed" } : row)))
    );

    expect((await placedRows(readPage)).rows[9]).toEqual({ id: 9, place: 9, title: "Renamed" });
    expect(asked).toEqual([0, 9, 18]);
  });

  test("fails with its caller's text when each of three walks finds a change", async () => {
    const { asked, readPage } = served(upTo(40), (rows) => rows.slice(1));

    await expect(stayingNumbers(readPage)).rejects.toThrow(KEPT_CHANGING);
    expect(asked.filter((offset) => offset === 0)).toHaveLength(3);
  });

  test("puts pages that answer out of order in the order of their offsets", async () => {
    const later = Promise.withResolvers<void>();

    const { rows } = await stayingNumbers(async (page) => {
      if (page.offset === 9) await later.promise;
      if (page.offset === 18) later.resolve();
      return pageOf(upTo(25), page);
    });

    expect(rows).toEqual(upTo(25));
  });
});

describe("a whole list that two equal walks must prove", () => {
  const movedUp = (rows: readonly number[], comes: number) => {
    const moves = rows.at(-3) ?? 0;
    return [moves, ...rows.slice(1).filter((row) => row !== moves), comes];
  };

  test("holds a row that moves up while one goes and one comes", async () => {
    const { asked, readPage } = served(
      upTo(25),
      after(1, (rows) => movedUp(rows, 25))
    );

    expect((await movingNumbers(readPage)).rows).toEqual([22, ...upTo(22).slice(1), 23, 24, 25]);
    expect(asked).toEqual([0, 9, 18, 0, 9, 18, 0, 9, 18]);
  });

  test("takes one walk when it is one page", async () => {
    const { asked, readPage } = served(upTo(9));

    expect((await movingNumbers(readPage)).rows).toEqual(upTo(9));
    expect(asked).toEqual([0]);
  });

  test.each([1, 2, 3, 4, 5])(
    "does not fail for one change alone, after request %i",
    async (request) => {
      const { readPage } = served(
        upTo(25),
        after(request, (rows) => rows.filter((row) => row !== 3))
      );

      expect((await movingNumbers(readPage)).rows).toEqual([0, 1, 2, ...upTo(25).slice(4)]);
    }
  );

  test("fails with its caller's text when no walk equals the one before it", async () => {
    const { asked, readPage } = served(upTo(25), (rows, request) => movedUp(rows, 100 + request));

    await expect(movingNumbers(readPage)).rejects.toThrow(KEPT_CHANGING);
    expect(asked.filter((offset) => offset === 0)).toHaveLength(4);
  });
});

describe("the pages of a whole list", () => {
  test("load while four reads of the same list have no answer", async () => {
    const held = Promise.withResolvers<RowPage<number>>();
    const waiting = upTo(4).map(() => stayingNumbers(() => held.promise));
    let loaded: readonly number[] | undefined;

    const read = stayingNumbers(async (page) => pageOf(upTo(25), page)).then(({ rows }) => {
      loaded = rows;
    });
    await turn();
    const loadedMeanwhile = loaded;
    held.resolve({ items: [], total: 0 });
    await Promise.all([read, ...waiting]);

    expect(loadedMeanwhile).toEqual(upTo(25));
  });

  test("are at most four at once for each of two reads", async () => {
    const readers = [heldPages(75), heldPages(75)];

    const reads = await Promise.all(
      readers.map(async ({ answerEach, readPage }) => {
        const read = stayingNumbers(readPage);
        await answerEach(read);
        return read;
      })
    );

    expect(reads.map(({ rows }) => rows)).toEqual([upTo(75), upTo(75)]);
    expect(readers.map(({ mostOut }) => mostOut())).toEqual([4, 4]);
  });

  test("start none after one fails, and the read fails before the others answer", async () => {
    const pages = heldPages(60);
    const failure = new Error("refused");
    const ended: unknown[] = [];
    const read = stayingNumbers(pages.readPage).then(
      () => ended.push(undefined),
      (error: unknown) => ended.push(error)
    );
    try {
      await turn();
      expect(pages.asked).toEqual([0]);
      pages.out[0]?.resolve();
      await turn();
      expect(pages.asked).toEqual([0, 9, 18, 27, 36]);
      pages.out[1]?.reject(failure);
      await turn();
      expect(ended).toEqual([failure]);
      expect(pages.out).toHaveLength(3);
    } finally {
      await pages.answerEach(read);
    }
    expect(pages.asked).toEqual([0, 9, 18, 27, 36]);
  });

  test("are the first alone when that one fails, with its error", async () => {
    const failure = new Error("first page refused");
    const asked: number[] = [];

    const read = stayingNumbers(async ({ offset }) => {
      asked.push(offset);
      throw failure;
    });

    await expect(read).rejects.toBe(failure);
    expect(asked).toEqual([0]);
  });

  test("have four shared slots again after a read that failed", async () => {
    const sharing = wholeList<RowPage<number>, number>({
      ...numberRules,
      pageSlot: pageSlots(),
      rowsMove: "never",
    });
    const refused = heldPages(60);
    const failed = sharing(refused.readPage).catch((error: unknown) => error);
    await turn();
    refused.out[0]?.resolve();
    await turn();
    refused.out[1]?.reject(new Error("refused"));
    await refused.answerEach(failed);

    const pages = heldPages(60);
    const read = sharing(pages.readPage);
    await pages.answerEach(read);

    expect(pages.mostOut()).toBe(4);
    expect((await read).rows).toEqual(upTo(60));
  });
});

describe("a whole list that only grows at its end", () => {
  const growingNumbers = wholeGrowingList({ keptChanging: KEPT_CHANGING, limit: 10 });

  const landsAt = (rows: readonly number[], row: number) => [...rows, row].sort((a, b) => a - b);

  test("holds each row once, in one walk, while one lands at its end after every page", async () => {
    const { asked, readPage } = served(upTo(25), (rows) => [...rows, rows.length]);

    expect(await growingNumbers(readPage)).toEqual(upTo(27));
    expect(asked).toEqual([0, 9, 18]);
  });

  test("holds a row that lands among the read ones between two pages", async () => {
    const { readPage } = served(
      upTo(25),
      after(1, (rows) => landsAt(rows, 3.5))
    );

    expect(await growingNumbers(readPage)).toEqual(landsAt(upTo(25), 3.5));
  });

  test("fails with its caller's text when a row lands among the read ones in each of three walks", async () => {
    const { asked, readPage } = served(upTo(25), (rows, request) =>
      landsAt(rows, 3 + request / 10)
    );

    await expect(growingNumbers(readPage)).rejects.toThrow(KEPT_CHANGING);
    expect(asked.filter((offset) => offset === 0)).toHaveLength(3);
  });
});
