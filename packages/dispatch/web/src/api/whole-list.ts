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
  const rows: Row[] = [];
  let listed: number | undefined;
  for (;;) {
    const last = rows.at(-1);
    const offset = last === undefined ? 0 : rows.length - 1;
    const { items, total } = await readPage({ limit: WHOLE_LIST_PAGE, offset });
    listed ??= total;
    if (total !== listed) return undefined;
    const page = items ?? [];
    if (last !== undefined && (page[0] === undefined || keyOf(page[0]) !== keyOf(last))) {
      return undefined;
    }
    const added = last === undefined ? page : page.slice(1);
    rows.push(...added);
    if (rows.length === total) {
      return new Set(rows.map(keyOf)).size === total ? rows : undefined;
    }
    if (added.length === 0 || rows.length > total) return undefined;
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
