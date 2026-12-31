interface RowPage<Row> {
  readonly items: readonly Row[] | null;
  readonly total: number;
}

/** Reads a paged list to its end. A list that ends before its total is an error, not a short list. */
export async function everyRow<Row>(
  readPage: (offset: number) => Promise<RowPage<Row>>
): Promise<Row[]> {
  const rows: Row[] = [];
  for (;;) {
    const { items, total } = await readPage(rows.length);
    rows.push(...(items ?? []));
    if (rows.length >= total) return rows;
    if (!items?.length) {
      throw new Error(`the list ended after ${rows.length} of its ${total} rows`);
    }
  }
}
