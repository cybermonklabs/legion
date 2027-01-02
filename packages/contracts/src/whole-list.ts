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

type ReadProjects = (address: string) => Promise<ListPage<{ readonly key: string }>>;

export async function projectKeys(read: ReadProjects): Promise<string[]> {
  const projects = await everyRow(
    ({ limit, offset }) => read(`/api/v2/projects?limit=${limit}&offset=${offset}`),
    ({ key }) => key,
    "The projects kept changing while they were read. Read them again."
  );
  return projects.map(({ key }) => key);
}

/**
 * @internal A list of issues answers 200 with no rows for a project that the reader cannot see, so
 * a program that is told its projects asks for them here first.
 */
export async function requireProjects(
  read: ReadProjects,
  projects: readonly string[]
): Promise<void> {
  const listed = new Set(await projectKeys(read));
  const missing = projects.filter((project) => !listed.has(project));
  if (missing.length > 0) {
    throw new Error(`Dispatch lists no project ${missing.join(", ")} for this reader.`);
  }
}

interface LinkedPage<Row> {
  readonly items: readonly Row[] | null;
  readonly next: string | null;
}

export async function rowsOfEveryPage<Row>(
  first: string,
  readPage: (address: string) => Promise<LinkedPage<Row>>
): Promise<Row[]> {
  const rows: Row[] = [];
  let address: string | null = first;
  while (address !== null) {
    const page: Partial<LinkedPage<Row>> | null = await readPage(address);
    const { items, next } = page ?? {};
    if (
      (items !== null && !Array.isArray(items)) ||
      (next !== null && !(typeof next === "string" && next.startsWith("/")))
    ) {
      throw new WholeListUnread(`GET ${address} answered something other than a page of a list.`);
    }
    rows.push(...(items ?? []));
    address = next;
  }
  return rows;
}
