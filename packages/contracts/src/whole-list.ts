export const WHOLE_LIST_PAGE = 200;

const WHOLE_LIST_READINGS = 3;

export interface ListPage<Row> {
  readonly items: readonly Row[] | null;
  readonly total: number;
}

export class WholeListUnread extends Error {}

type ReadPage<Row> = (page: { limit: number; offset: number }) => Promise<ListPage<Row>>;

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

export async function everyRow<Row>(
  readPage: ReadPage<Row>,
  keyOf: (row: Row) => string,
  keptChanging: string
): Promise<Row[]> {
  for (let reading = 0; reading < WHOLE_LIST_READINGS; reading += 1) {
    const rows = await readOnce(readPage, keyOf);
    if (rows !== undefined) return rows;
  }
  throw new WholeListUnread(keptChanging);
}

export function newestHeartbeatFirst(
  left: { readonly last_seen: number; readonly session_id: string },
  right: { readonly last_seen: number; readonly session_id: string }
): number {
  return right.last_seen - left.last_seen || (left.session_id < right.session_id ? -1 : 1);
}

export const AGENT_MAY_BE_MISSING =
  "An agent may be missing from this list: Envoy could not read what every agent follows.";

export function countOfAgents(listed: number, incomplete: boolean | undefined): string {
  if (incomplete !== true) return String(listed);
  return listed === 0 ? "unknown" : `${listed} or more`;
}
