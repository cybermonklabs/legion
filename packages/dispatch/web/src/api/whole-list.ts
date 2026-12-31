import { withPageSlot } from "./issue-pages";

export const LIST_PAGE_ROWS = 200;

export interface ListPage<Row> {
  readonly items: readonly Row[] | null;
  readonly total: number;
}

export async function wholeList<Row>(
  readPage: (page: { limit: number; offset: number }) => Promise<ListPage<Row>>,
  keyOf: (row: Row) => string | number
): Promise<Row[]> {
  const read = (offset: number) => readPage({ limit: LIST_PAGE_ROWS, offset });
  for (let attempt = 0; attempt < 3; attempt += 1) {
    const first = await read(0);
    const offsets: number[] = [];
    for (let offset = LIST_PAGE_ROWS; offset < first.total; offset += LIST_PAGE_ROWS) {
      offsets.push(offset);
    }
    const pages = [
      first,
      ...(await Promise.all(offsets.map((offset) => withPageSlot(() => read(offset))))),
    ];
    const rows = new Map<string | number, Row>();
    for (const page of pages) {
      for (const row of page.items ?? []) rows.set(keyOf(row), row);
    }
    if (pages.every((page) => page.total === rows.size)) return [...rows.values()];
  }
  throw new Error("The list kept changing while it was read. Try again.");
}
