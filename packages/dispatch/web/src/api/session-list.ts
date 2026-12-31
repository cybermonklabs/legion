export const SESSION_LIST_PAGE = 200;

interface ListedSession {
  readonly session_id: string;
  readonly last_seen: number;
}

type ReadSessionPage<Row> = (page: {
  limit: number;
  sort: "session_id";
  after?: string;
}) => Promise<{ readonly items: readonly Row[] | null }>;

const newestFirst = (left: ListedSession, right: ListedSession) =>
  right.last_seen - left.last_seen || (left.session_id < right.session_id ? -1 : 1);

export async function everySession<Row extends ListedSession>(
  readPage: ReadSessionPage<Row>
): Promise<Row[]> {
  const found: Row[] = [];
  let page: readonly Row[];
  do {
    const after = found.at(-1)?.session_id;
    const answer = await readPage({
      limit: SESSION_LIST_PAGE,
      sort: "session_id",
      ...(after !== undefined && { after }),
    });
    page = answer.items ?? [];
    found.push(...page);
  } while (page.length === SESSION_LIST_PAGE);
  return found.sort(newestFirst);
}
