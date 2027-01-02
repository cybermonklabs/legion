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
}: WholeListRules<Page, Row>) {
  return async (
    readPage: (page: PageRequest) => Promise<Page>,
    signal?: AbortSignal
  ): Promise<{ first: Page; rows: Row[] }> => {
    const withPageSlot = pageSlot ?? pageSlots();
    const context = readContext();
    let expected = Math.max(1, context.claimedAt?.length ?? 0);
    context.listPages = expected;
    const failed = new AbortController();
    const ends = signal === undefined ? failed.signal : AbortSignal.any([signal, failed.signal]);
    const readInSlot = (offset: number) =>
      withPageSlot(async () => {
        failed.signal.throwIfAborted();
        try {
          return await readingAs(context, () => readPage({ limit, offset }));
        } catch (error) {
          failed.abort(error);
          throw error;
        }
      });
    const read = (offset: number) => {
      const start = claimAhead(context, ends);
      return start === undefined ? readInSlot(offset) : start.then(() => readInSlot(offset));
    };
    let lastOrder: string | undefined;
    let lastWalk: { first: Page; rows: Row[] } | undefined;
    for (let walk = 0; walk < WALKS || (walk === WALKS && lastOrder !== undefined); walk += 1) {
      const asked: Promise<Page>[] = [];
      const pageAt = (index: number) => (asked[index] ??= read(index * (limit - 1)));
      for (let index = 0; index < expected; index += 1) pageAt(index).catch(() => undefined);
      const first = await pageAt(0);
      const needed = Math.max(1, Math.ceil((first.total - 1) / (limit - 1)));
      const pages: Page[] = await Promise.all(
        Array.from({ length: needed }, (_, index) => pageAt(index))
      );
      if (rowsOf(pages.at(-1) ?? first)?.length === limit) pages.push(await pageAt(needed));
      expected = pages.length;
      context.listPages = expected;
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
