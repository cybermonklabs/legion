export const WHOLE_LIST_PAGE = 200;

const WHOLE_LIST_READINGS = 3;

export interface ListPage<Row> {
  readonly items: readonly Row[] | null;
  readonly total: number;
}

export interface LinkedListPage<Row> extends ListPage<Row> {
  readonly next: string | null;
}

export class WholeListUnread extends Error {}

type ReadPage<Row> = (page: { limit: number; offset: number }) => Promise<ListPage<Row>>;

type ReadLinkedPage<Row> = (next: string | undefined) => Promise<LinkedListPage<Row>>;

async function readOnce<Row>(
  readPage: ReadPage<Row>,
  keyOf: (row: Row) => string
): Promise<Row[] | undefined> {
  const rows: Row[] = [];
  let listed: number | undefined;
  for (;;) {
    const last = rows.at(-1);
    const answer: Partial<ListPage<Row>> | null = await readPage({
      limit: WHOLE_LIST_PAGE,
      offset: last === undefined ? 0 : rows.length - 1,
    });
    const { items, total } = answer ?? {};
    if ((items !== null && !Array.isArray(items)) || typeof total !== "number") {
      throw new WholeListUnread("Dispatch returned an invalid list.");
    }
    listed ??= total;
    if (total !== listed) return undefined;
    const page: readonly Row[] = items ?? [];
    if (last !== undefined && (page[0] === undefined || keyOf(page[0]) !== keyOf(last))) {
      return undefined;
    }
    const added = last === undefined ? page : page.slice(1);
    rows.push(...added);
    if (rows.length === total && page.length < WHOLE_LIST_PAGE) {
      return new Set(rows.map(keyOf)).size === total ? rows : undefined;
    }
    if (added.length === 0 || rows.length > total) return undefined;
  }
}

async function followOnce<Row>(
  readPage: ReadLinkedPage<Row>,
  keyOf: (row: Row) => string
): Promise<Row[] | undefined> {
  const first = await readPage(undefined);
  const rows = [...(first.items ?? [])];
  for (let { next } = first; next; ) {
    const page = await readPage(next);
    const items = page.items ?? [];
    rows.push(...items);
    if (page.total !== first.total || items.length === 0 || rows.length > page.total) {
      return undefined;
    }
    next = page.next;
  }
  return new Set(rows.map(keyOf)).size === first.total ? rows : undefined;
}

async function wholeReading<Row>(
  readOnceMore: () => Promise<Row[] | undefined>,
  keptChanging: string
): Promise<Row[]> {
  for (let reading = 0; reading < WHOLE_LIST_READINGS; reading += 1) {
    const rows = await readOnceMore();
    if (rows !== undefined) return rows;
  }
  throw new WholeListUnread(keptChanging);
}

export function everyRow<Row>(
  readPage: ReadPage<Row>,
  keyOf: (row: Row) => string,
  keptChanging: string
): Promise<Row[]> {
  return wholeReading(() => readOnce(readPage, keyOf), keptChanging);
}

export function everyLinkedRow<Row>(
  readPage: ReadLinkedPage<Row>,
  keyOf: (row: Row) => string,
  keptChanging: string
): Promise<Row[]> {
  return wholeReading(() => followOnce(readPage, keyOf), keptChanging);
}
