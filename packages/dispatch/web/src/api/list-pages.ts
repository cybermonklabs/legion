const PAGES_IN_FLIGHT = 4;
const ROWS_SHARED_WITH_PAGE_BEFORE = 1;

export interface ListPage<Row> {
  readonly items: readonly Row[] | null;
  readonly total: number;
}

interface PagedList<Row> {
  readonly keyOf: (row: Row) => string;
  readonly meets: (last: Row, first: Row) => boolean;
  readonly noun: string;
  readonly pageRows: number;
  readonly totalsMustHold: boolean;
}

export function everyRowOf<Row>({
  keyOf,
  meets,
  noun,
  pageRows,
  totalsMustHold,
}: PagedList<Row>): (
  readPage: (page: { limit: number; offset: number }) => Promise<ListPage<Row>>
) => Promise<Row[]> {
  const step = pageRows - ROWS_SHARED_WITH_PAGE_BEFORE;
  const waiting: (() => void)[] = [];
  let pagesOut = 0;

  async function withPageSlot(read: () => Promise<ListPage<Row>>): Promise<ListPage<Row>> {
    if (pagesOut < PAGES_IN_FLIGHT) {
      pagesOut += 1;
    } else {
      const place = Promise.withResolvers<void>();
      waiting.push(place.resolve);
      await place.promise;
    }
    try {
      return await read();
    } finally {
      const next = waiting.shift();
      if (next === undefined) pagesOut -= 1;
      else next();
    }
  }

  return async (readPage) => {
    let failure: { error: unknown } | undefined;
    const read = (offset: number) =>
      withPageSlot(async () => {
        if (failure !== undefined) throw failure.error;
        try {
          return await readPage({ limit: pageRows, offset });
        } catch (error) {
          failure ??= { error };
          throw error;
        }
      });
    for (let attempt = 0; attempt < 3; attempt += 1) {
      const first = await read(0);
      const offsets: number[] = [];
      for (let offset = step; offset + ROWS_SHARED_WITH_PAGE_BEFORE < first.total; offset += step) {
        offsets.push(offset);
      }
      const pages = [first, ...(await Promise.all(offsets.map(read)))];
      const rows = new Map<string, Row>();
      for (const page of pages) {
        for (const row of page.items ?? []) rows.set(keyOf(row), row);
      }
      const consistent = pages.every((page, index) => {
        if (totalsMustHold && page.total !== rows.size) return false;
        if (index === 0) return true;
        const last = pages[index - 1]?.items?.at(-1);
        const next = page.items?.[0];
        return last !== undefined && next !== undefined && meets(last, next);
      });
      if (consistent) return [...rows.values()];
    }
    throw new Error(`The ${noun} kept changing while they were read. Try again.`);
  };
}
