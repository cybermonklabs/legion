const PAGES_IN_FLIGHT = 4;
const WALKS = 3;
const ROWS_SHARED_WITH_PAGE_BEFORE = 1;

export interface RowsPage<Row> {
  readonly items: readonly Row[] | null;
  readonly total: number;
}

type PageSlot = <Page>(read: () => Promise<Page>) => Promise<Page>;

export interface PagedList<Row> {
  readonly ifItKeepsMoving: "rows" | { readonly error: string };
  readonly keyOf: (row: Row) => string;
  readonly meets?: (last: Row, first: Row) => boolean;
  readonly slot: PageSlot;
  readonly totalsMustHold?: boolean;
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
  {
    ifItKeepsMoving,
    keyOf,
    meets = (last, first) => keyOf(last) === keyOf(first),
    slot,
    totalsMustHold = false,
  }: PagedList<Row>
): Promise<Row[]> {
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
  for (let walk = 1; ; walk += 1) {
    const first = await read(0);
    const step = (first.items?.length ?? 0) - ROWS_SHARED_WITH_PAGE_BEFORE;
    const totalReadAtOnce = walk < WALKS ? first.total : 0;
    const offsets: number[] = [];
    for (
      let offset = step;
      step > 0 && offset + ROWS_SHARED_WITH_PAGE_BEFORE < totalReadAtOnce;
      offset += step
    ) {
      offsets.push(offset);
    }
    const pages = [first, ...(await Promise.all(offsets.map(read)))];
    let { total } = pages.at(-1) ?? first;
    while (step > 0 && step * pages.length + ROWS_SHARED_WITH_PAGE_BEFORE < total) {
      const page = await read(step * pages.length);
      pages.push(page);
      total = page.total;
    }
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
    if (walk === WALKS) {
      if (ifItKeepsMoving === "rows") return [...rows.values()];
      throw new Error(ifItKeepsMoving.error);
    }
  }
}
