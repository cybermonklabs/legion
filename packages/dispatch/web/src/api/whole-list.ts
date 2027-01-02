import { claimAhead, readContext, readingAs } from "./read-purpose";

const PAGES_IN_FLIGHT = 4;
export const WALKS = 3;

export interface PageRequest {
  readonly limit: number;
  readonly offset: number;
}

type PageSlot = <Page>(read: () => Promise<Page>) => Promise<Page>;

interface WholeListRules<Page, Row> {
  readonly keptChanging?: string;
  readonly keyOf: (row: Row) => string;
  readonly limit: number;
  readonly pageSlot?: PageSlot;
  readonly rowsJoinAtEnd?: boolean;
  readonly rowsMoveUp?: boolean;
  readonly rowsOf: (page: Page) => readonly Row[] | null | undefined;
  readonly sameRow?: (before: Row, after: Row) => boolean;
  readonly walks?: number;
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
  rowsJoinAtEnd = false,
  rowsMoveUp = false,
  rowsOf,
  sameRow = () => true,
  walks = WALKS,
}: WholeListRules<Page, Row>) {
  return async (
    readPage: (page: PageRequest) => Promise<Page>
  ): Promise<{ first: Page; rows: Row[] }> => {
    const withPageSlot = pageSlot ?? pageSlots();
    const context = readContext();
    let failure: { error: unknown } | undefined;
    const readInSlot = (offset: number) =>
      withPageSlot(async () => {
        if (failure !== undefined) throw failure.error;
        try {
          return await readingAs(context, () => readPage({ limit, offset }));
        } catch (error) {
          failure ??= { error };
          throw error;
        }
      });
    const read = (offset: number) => {
      const start = claimAhead(context);
      return start === undefined ? readInSlot(offset) : start.then(() => readInSlot(offset));
    };
    let lastOrder: string | undefined;
    let lastWalk: { first: Page; rows: Row[] } | undefined;
    for (let walk = 0; walk < walks || (walk === walks && lastOrder !== undefined); walk += 1) {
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
      const complete = rowsJoinAtEnd
        ? rows.size >= first.total
        : pages.every(({ total }) => total === rows.size);
      const joined = pages.every((page, index) => {
        const previous = pages[index - 1];
        if (previous === undefined) return true;
        const before = rowsOf(previous)?.at(-1);
        const after = rowsOf(page)?.[0];
        return (
          before !== undefined &&
          after !== undefined &&
          keyOf(before) === keyOf(after) &&
          sameRow(before, after)
        );
      });
      const consistent = complete && joined;
      const order = consistent ? JSON.stringify([...rows.keys()]) : undefined;
      lastWalk = { first, rows: [...rows.values()] };
      if (consistent && (!rowsMoveUp || pages.length === 1 || order === lastOrder)) {
        return lastWalk;
      }
      lastOrder = order;
    }
    if (keptChanging !== undefined || lastWalk === undefined) throw new Error(keptChanging);
    return lastWalk;
  };
}
