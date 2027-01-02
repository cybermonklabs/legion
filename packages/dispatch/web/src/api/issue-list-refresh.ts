import type { IssueSummary } from "@legion/contracts";
import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import type { QueryFunctionContext } from "@tanstack/react-query";

import { inIssueListOrder } from "../lib/issue-order";
import { api } from "./client";
import type { IssueFilters, IssuePageQuery } from "./issue-pages";
import { namedRowsToRead, type RowNames, readNamedBeside } from "./query-refresh";
import { sameRead } from "./read-purpose";

type Answers = ReadonlyMap<string, IssueSummary | undefined>;

export function issueRowsIn(data: unknown): readonly IssueSummary[] {
  if (Array.isArray(data)) return data;
  if (typeof data !== "object" || data === null) return [];
  const { issues, items, pages } = data as Partial<Record<"issues" | "items" | "pages", unknown>>;
  return [
    ...issueRowsIn(issues),
    ...issueRowsIn(items),
    ...(Array.isArray(pages) ? pages.flatMap(issueRowsIn) : []),
  ];
}

async function readNamed(
  filters: IssueFilters,
  { keys, roots }: RowNames,
  signal: AbortSignal
): Promise<Answers> {
  const same = sameRead();
  const everyRow = async (query: IssuePageQuery): Promise<IssueSummary[]> => {
    const rows: IssueSummary[] = [];
    let page = await same(() => api.listIssuePage(query, { signal }));
    for (;;) {
      rows.push(...(page.items ?? []));
      const { next } = page;
      if (next === null) return rows;
      page = await same(() => api.nextIssuePage(next, { signal }));
    }
  };
  const byKey = async (named: readonly string[], within: IssueFilters): Promise<IssueSummary[]> => {
    const batches = Array.from(
      { length: Math.ceil(named.length / MAX_ISSUE_PAGE_LIMIT) },
      (_, at) => named.slice(at * MAX_ISSUE_PAGE_LIMIT, (at + 1) * MAX_ISSUE_PAGE_LIMIT)
    );
    const answered = await Promise.all(
      batches.map((key) => everyRow({ ...within, key, limit: key.length, sort: "created" }))
    );
    return answered.flat();
  };

  const named = new Set([...keys, ...roots]);
  const below = async (): Promise<IssueSummary[]> => {
    const { advances, moved, own, ...others } = filters;
    const parents = (await byKey(roots, {})).filter(({ progress }) => progress.children !== null);
    const rows = await Promise.all(
      parents.map(({ key: ancestor }) =>
        everyRow({ ...others, ancestor, limit: MAX_ISSUE_PAGE_LIMIT, sort: "created" })
      )
    );
    const found = new Map(rows.flat().map((row) => [row.key, row]));
    for (const key of named) found.delete(key);
    if (advances === undefined) return [...found.values()];
    for (const key of found.keys()) answers.set(key, undefined);
    return byKey([...found.keys()], filters);
  };

  const answers = new Map<string, IssueSummary | undefined>(
    [...named].map((key) => [key, undefined])
  );
  const answered = await Promise.all([byKey([...named], filters), below()]);
  for (const row of answered.flat()) answers.set(row.key, row);
  return answers;
}

function withAnswers(rows: IssueSummary[], answers: Answers): IssueSummary[] {
  if (answers.size === 0) return rows;
  const merged = new Map(rows.map((row) => [row.key, row]));
  for (const [key, answer] of answers) {
    const held = merged.get(key);
    if (answer === undefined) merged.delete(key);
    else if (held === undefined || held.last_seq <= answer.last_seq) merged.set(key, answer);
  }
  return [...merged.values()].sort(inIssueListOrder);
}

export async function readIssueList(
  { client, queryKey, signal }: QueryFunctionContext,
  filters: IssueFilters,
  partsAfter?: Promise<void>
): Promise<IssueSummary[]> {
  const query = client.getQueryCache().find({ exact: true, queryKey });
  const held = client.getQueryData<IssueSummary[]>(queryKey);
  if (query === undefined || held === undefined)
    return api.listIssues(filters, { signal, ...(partsAfter === undefined ? {} : { partsAfter }) });

  const named = namedRowsToRead(query);
  if (named !== undefined) {
    const answers = await readNamed(filters, named, signal);
    return withAnswers(client.getQueryData<IssueSummary[]>(queryKey) ?? held, answers);
  }

  const landed = new AbortController();
  const ends = AbortSignal.any([signal, landed.signal]);
  const shown = new Map<string, IssueSummary | undefined>();
  const stop = readNamedBeside(client, query, async (rows) => {
    const answers = await readNamed(filters, rows, ends);
    ends.throwIfAborted();
    for (const [key, row] of answers) shown.set(key, row);
    client.setQueryData<IssueSummary[]>(
      queryKey,
      (current) => current && withAnswers(current, answers)
    );
  });
  try {
    return withAnswers(await api.listIssues(filters, { signal }), shown);
  } finally {
    stop();
    landed.abort();
  }
}
