const PAGES_IN_FLIGHT = 4;

export interface RowsPage<Row> {
  readonly items: readonly Row[] | null;
  readonly total: number;
}

type PageSlot = <Page>(read: () => Promise<Page>) => Promise<Page>;

export interface MovingList<Row> {
  readonly keyOf: (row: Row) => string;
  readonly meets: (last: Row, first: Row) => boolean;
  readonly noun: string;
  readonly slot: PageSlot;
  readonly totalsMustHold: boolean;
}

export function pageSlots(): PageSlot {
  const waiting: (() => void)[] = [];
  let pagesOut = 0;
  return async (read) => {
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
  };
}

export async function everyRow<Row>(
  readPage: (offset: number) => Promise<RowsPage<Row>>,
  moving?: MovingList<Row>
): Promise<Row[]> {
  const slot = moving?.slot ?? pageSlots();
  const rowsShared = moving === undefined ? 0 : 1;
  let failure: { error: unknown } | undefined;
  const read = (offset: number) =>
    slot(async () => {
      if (failure !== undefined) throw failure.error;
      try {
        return await readPage(offset);
      } catch (error) {
        failure ??= { error };
        throw error;
      }
    });
  for (let attempt = 1; ; attempt += 1) {
    const first = await read(0);
    const step = (first.items?.length ?? 0) - rowsShared;
    const offsets: number[] = [];
    for (let offset = step; step > 0 && offset + rowsShared < first.total; offset += step) {
      offsets.push(offset);
    }
    const pages = [first, ...(await Promise.all(offsets.map(read)))];
    if (moving === undefined) return pages.flatMap(({ items }) => items ?? []);
    const { keyOf, meets, noun, totalsMustHold } = moving;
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
    if (attempt === 3) {
      throw new Error(`The ${noun} kept changing while they were read. Try again.`);
    }
  }
}
