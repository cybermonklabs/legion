export const nextOffsetPage = (last: {
  offset: number;
  rows?: readonly unknown[] | null;
  total: number;
}): number | undefined => {
  const read = last.offset + (last.rows ?? []).length;
  return read < last.total ? read : undefined;
};

interface OffsetPage {
  readonly items: readonly unknown[] | null;
  readonly offset: number;
  readonly total: number;
}

const LARGEST_PAGE = 200;

export async function everyPage<Page extends OffsetPage>(
  readPage: (page: { limit: number; offset: number }) => Promise<Page>
): Promise<[Page, ...Page[]]> {
  let last = await readPage({ limit: LARGEST_PAGE, offset: 0 });
  const pages: [Page, ...Page[]] = [last];
  for (;;) {
    const next = nextOffsetPage({ offset: last.offset, rows: last.items, total: last.total });
    if (next === undefined || next === last.offset) return pages;
    last = await readPage({ limit: LARGEST_PAGE, offset: next });
    pages.push(last);
  }
}
