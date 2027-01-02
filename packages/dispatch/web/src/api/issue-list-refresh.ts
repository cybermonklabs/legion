import type { IssueSummary } from "@legion/contracts";
import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import type { QueryClient, QueryFunctionContext } from "@tanstack/react-query";

import { inIssueListOrder } from "../lib/issue-order";
import { api } from "./client";
import type { IssueFilters, IssuePageQuery } from "./issue-pages";
import { type RowNames, readNamedBeside, takeNamedRows } from "./query-refresh";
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

function withCachedDescendants(client: QueryClient, roots: readonly string[]): Set<string> {
  const reached = new Set(roots);
  if (reached.size === 0) return reached;
  const children = new Map<string, string[]>();
  for (const [, data] of client.getQueriesData({ queryKey: ["issues"] })) {
    for (const { key, parent } of issueRowsIn(data)) {
      if (parent === null) continue;
      const known = children.get(parent);
      if (known === undefined) children.set(parent, [key]);
      else known.push(key);
    }
  }
  for (const key of reached) {
    for (const child of children.get(key) ?? []) reached.add(child);
  }
  return reached;
}

async function readNamed(
  client: QueryClient,
  filters: IssueFilters,
  { keys, roots }: RowNames,
  held: readonly IssueSummary[],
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

  const named = [...new Set([...keys, ...withCachedDescendants(client, roots)])];
  const answers = new Map<string, IssueSummary | undefined>(named.map((key) => [key, undefined]));
  const batches = Array.from({ length: Math.ceil(named.length / MAX_ISSUE_PAGE_LIMIT) }, (_, at) =>
    named.slice(at * MAX_ISSUE_PAGE_LIMIT, (at + 1) * MAX_ISSUE_PAGE_LIMIT)
  );
  const answered = await Promise.all(
    batches.map((key) => everyRow({ ...filters, key, limit: key.length, sort: "created" }))
  );
  for (const row of answered.flat()) answers.set(row.key, row);
  if (filters.advances === undefined) return answers;

  const parents = roots.filter((root) => {
    const row = answers.get(root) ?? held.find(({ key }) => key === root);
    return row === undefined || row.progress.children !== null;
  });
  const below = await Promise.all(
    parents.map((ancestor) =>
      everyRow({ ...filters, ancestor, limit: MAX_ISSUE_PAGE_LIMIT, sort: "created" })
    )
  );
  for (const row of below.flat()) answers.set(row.key, row);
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
  filters: IssueFilters
): Promise<IssueSummary[]> {
  const query = client.getQueryCache().find({ exact: true, queryKey });
  const held = client.getQueryData<IssueSummary[]>(queryKey);
  if (query === undefined || held === undefined) return api.listIssues(filters, { signal });

  const named = takeNamedRows(query);
  if (named !== undefined) {
    const answers = await readNamed(client, filters, named, held, signal);
    return withAnswers(client.getQueryData<IssueSummary[]>(queryKey) ?? held, answers);
  }

  const landed = new AbortController();
  const ends = AbortSignal.any([signal, landed.signal]);
  const shown = new Map<string, IssueSummary | undefined>();
  const stop = readNamedBeside(client, query, async (rows) => {
    const answers = await readNamed(
      client,
      filters,
      rows,
      client.getQueryData<IssueSummary[]>(queryKey) ?? held,
      ends
    );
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
