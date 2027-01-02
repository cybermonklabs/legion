export const WHOLE_LIST_PAGE = 200;

const WHOLE_LIST_READINGS = 3;

export interface ListPage<Row> {
  readonly items: readonly Row[] | null;
  readonly next?: string | null;
  readonly total: number;
}

export class WholeListUnread extends Error {}

type ReadPage<Row> = (page: { limit: number; offset: number }) => Promise<ListPage<Row>>;

type ReadNext<Row> = (address: string) => Promise<ListPage<Row>>;

const INVALID_LIST = "Dispatch returned an invalid list.";

interface Page<Row> {
  readonly next: string | null | undefined;
  readonly rows: readonly Row[];
  readonly total: number;
}

function pageOf<Row>(answer: Partial<ListPage<Row>> | null): Page<Row> {
  const { items, next, total } = answer ?? {};
  if (
    (items !== null && !Array.isArray(items)) ||
    typeof total !== "number" ||
    (next !== undefined && next !== null && typeof next !== "string")
  ) {
    throw new WholeListUnread(INVALID_LIST);
  }
  return { next, rows: items ?? [], total };
}

async function followed<Row>(
  first: Page<Row>,
  readNext: ReadNext<Row>,
  keyOf: (row: Row) => string
): Promise<Row[] | undefined> {
  const rows = new Map<string, Row>();
  for (let page = first; ; ) {
    const held = rows.size;
    for (const row of page.rows) rows.set(keyOf(row), row);
    if (page.next === undefined) return undefined;
    if (page.next === null) return [...rows.values()];
    if (rows.size === held) throw new WholeListUnread(INVALID_LIST);
    page = pageOf(await readNext(page.next));
  }
}

async function readOnce<Row>(
  readPage: ReadPage<Row>,
  keyOf: (row: Row) => string,
  readNext: ReadNext<Row> | undefined
): Promise<Row[] | undefined> {
  const rows: Row[] = [];
  let listed: number | undefined;
  for (;;) {
    const last = rows.at(-1);
    const answer = pageOf(
      await readPage({
        limit: WHOLE_LIST_PAGE,
        offset: last === undefined ? 0 : rows.length - 1,
      })
    );
    const { rows: page, total } = answer;
    if (readNext !== undefined && answer.next !== undefined) {
      return last === undefined ? followed(answer, readNext, keyOf) : undefined;
    }
    listed ??= total;
    if (total !== listed) return undefined;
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

export async function everyRow<Row>(
  readPage: ReadPage<Row>,
  keyOf: (row: Row) => string,
  keptChanging: string,
  readNext?: ReadNext<Row>
): Promise<Row[]> {
  for (let reading = 0; reading < WHOLE_LIST_READINGS; reading += 1) {
    const rows = await readOnce(readPage, keyOf, readNext);
    if (rows !== undefined) return rows;
  }
  throw new WholeListUnread(keptChanging);
}
