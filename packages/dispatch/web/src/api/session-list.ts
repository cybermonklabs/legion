export const SESSION_LIST_PAGE = 200;

const SESSION_LIST_READS = 3;

interface ListedSession {
  readonly session_id: string;
  readonly last_seen: number;
}

type ReadSessionPage<Row> = (page: {
  limit: number;
  offset: number;
}) => Promise<{ readonly items: readonly Row[] | null; readonly total: number }>;

const newestFirst = (left: ListedSession, right: ListedSession) =>
  right.last_seen - left.last_seen || (left.session_id < right.session_id ? -1 : 1);

export async function everySession<Row extends ListedSession>(
  readPage: ReadSessionPage<Row>
): Promise<Row[]> {
  const found = new Map<string, Row>();
  let listed: number | undefined;
  for (let read = 0; read < SESSION_LIST_READS; read += 1) {
    for (let offset = 0; offset === 0 || offset < (listed ?? 0); offset += SESSION_LIST_PAGE) {
      const { items, total } = await readPage({ limit: SESSION_LIST_PAGE, offset });
      if (total !== listed || found.size > total) found.clear();
      listed = total;
      for (const row of items ?? []) found.set(row.session_id, row);
      if (found.size === total) return [...found.values()].sort(newestFirst);
    }
  }
  throw new Error("This list kept changing while it was read. Try again.");
}
