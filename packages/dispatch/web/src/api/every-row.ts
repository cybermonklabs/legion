interface RowsPage<Row> {
  readonly items: readonly Row[] | null;
  readonly total: number;
}

export async function everyRow<Row>(
  readPage: (offset: number) => Promise<RowsPage<Row>>
): Promise<Row[]> {
  const rows: Row[] = [];
  for (;;) {
    const page = await readPage(rows.length);
    const items = page.items ?? [];
    rows.push(...items);
    if (items.length === 0 || rows.length >= page.total) return rows;
  }
}
