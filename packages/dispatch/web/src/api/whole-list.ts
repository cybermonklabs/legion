export const WHOLE_LIST_PAGE = 200;

const WHOLE_LIST_READS = 3;

interface ListPage<Row> {
  readonly items: readonly Row[] | null;
  readonly total: number;
}

type ReadPage<Row> = (page: { limit: number; offset: number }) => Promise<ListPage<Row>>;

async function readOnce<Row>(
  readPage: ReadPage<Row>,
  keyOf: (row: Row) => string
): Promise<Row[] | undefined> {
  const rows = new Map<string, Row>();
  let offset = 0;
  let listed: number | undefined;
  for (;;) {
    const { items, total } = await readPage({ limit: WHOLE_LIST_PAGE, offset });
    listed ??= total;
    for (const row of items ?? []) rows.set(keyOf(row), row);
    offset += items?.length ?? 0;
    if (total !== listed || rows.size !== offset) return undefined;
    if (offset === total) return [...rows.values()];
    if (!items?.length || offset > total) return undefined;
  }
}

export async function everyRow<Row>(
  readPage: ReadPage<Row>,
  keyOf: (row: Row) => string
): Promise<Row[]> {
  for (let read = 0; read < WHOLE_LIST_READS; read += 1) {
    const rows = await readOnce(readPage, keyOf);
    if (rows !== undefined) return rows;
  }
  throw new Error("This list kept changing while it was read. Try again.");
}
