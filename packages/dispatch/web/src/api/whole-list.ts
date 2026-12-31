const PAGES_IN_FLIGHT = 4;
const WALKS = 3;

export interface PageRequest {
  readonly limit: number;
  readonly offset: number;
}

type PageSlot = <Page>(read: () => Promise<Page>) => Promise<Page>;

type RowsMove<Row> =
  | "never"
  | { readonly mustEqual: "two walks" | ((sharedRow: Row) => readonly unknown[]) };

interface WholeListRules<Page, Row> {
  readonly keptChanging: string;
  readonly keyOf: (row: Row) => string;
  readonly limit: number;
  readonly pageSlot?: PageSlot;
  readonly rowsMove: RowsMove<Row>;
  readonly rowsOf: (page: Page) => readonly Row[] | null | undefined;
}

export function pageSlots(): PageSlot {
  let pagesOut = 0;
  const waiting: (() => void)[] = [];
  return async <Page>(read: () => Promise<Page>): Promise<Page> => {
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

export function wholeList<Page extends { readonly total: number }, Row>({
  keptChanging,
  keyOf,
  limit,
  pageSlot,
  rowsMove,
  rowsOf,
}: WholeListRules<Page, Row>) {
  const mustEqual = rowsMove === "never" ? undefined : rowsMove.mustEqual;
  const sharedRow = (row: Row) =>
    JSON.stringify([keyOf(row), ...(typeof mustEqual === "function" ? mustEqual(row) : [])]);
  return async (
    readPage: (page: PageRequest) => Promise<Page>
  ): Promise<{ first: Page; rows: Row[] }> => {
    const withPageSlot = pageSlot ?? pageSlots();
    let failure: { error: unknown } | undefined;
    const read = (offset: number) =>
      withPageSlot(async () => {
        if (failure !== undefined) throw failure.error;
        try {
          return await readPage({ limit, offset });
        } catch (error) {
          failure ??= { error };
          throw error;
        }
      });
    let lastOrder: string | undefined;
    for (let walk = 0; walk < WALKS || (walk === WALKS && lastOrder !== undefined); walk += 1) {
      const first = await read(0);
      const offsets: number[] = [];
      for (let offset = limit - 1; offset + 1 < first.total; offset += limit - 1) {
        offsets.push(offset);
      }
      const pages = [first, ...(await Promise.all(offsets.map(read)))];
      if (rowsOf(pages.at(-1) ?? first)?.length === limit) {
        pages.push(await read(pages.length * (limit - 1)));
      }
      const rows = new Map<string, Row>();
      for (const page of pages) {
        for (const row of rowsOf(page) ?? []) rows.set(keyOf(row), row);
      }
      const consistent = pages.every((page, index) => {
        if (page.total !== rows.size) return false;
        const previous = pages[index - 1];
        if (previous === undefined) return true;
        const before = rowsOf(previous)?.at(-1);
        const after = rowsOf(page)?.[0];
        return (
          before !== undefined && after !== undefined && sharedRow(before) === sharedRow(after)
        );
      });
      const order = consistent ? JSON.stringify([...rows.keys()]) : undefined;
      if (consistent && (mustEqual !== "two walks" || pages.length === 1 || order === lastOrder)) {
        return { first, rows: [...rows.values()] };
      }
      lastOrder = order;
    }
    throw new Error(keptChanging);
  };
}

interface GrowingListPage<Row> {
  readonly items: readonly Row[] | null;
  readonly total: number;
}

export function wholeGrowingList({
  keptChanging,
  limit,
}: {
  readonly keptChanging: string;
  readonly limit: number;
}) {
  return async <Row>(
    readPage: (page: PageRequest) => Promise<GrowingListPage<Row>>
  ): Promise<Row[]> => {
    for (let walk = 0; walk < WALKS; walk += 1) {
      const rows: Row[] = [];
      for (;;) {
        const last = rows.at(-1);
        const page = await readPage({
          limit,
          offset: last === undefined ? 0 : rows.length - 1,
        });
        const read = page.items ?? [];
        if (last !== undefined && JSON.stringify(read[0]) !== JSON.stringify(last)) break;
        const next = last === undefined ? read : read.slice(1);
        rows.push(...next);
        if (next.length === 0 || rows.length >= page.total) return rows;
      }
    }
    throw new Error(keptChanging);
  };
}
