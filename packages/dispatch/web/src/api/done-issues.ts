import type { IssueListItemV2, PlanFacts } from "@legion/contracts/dispatch-api-v2";
import { queryOptions } from "@tanstack/react-query";

import { type ClosedWindow, windowEnds } from "../lib/closed-window";
import { api, isReadRefusal } from "./client";
import { readIssueList } from "./issue-list-refresh";
import type { Query } from "./paths";
import { boardMovesSettled, projectIssuesQueryKey } from "./queries";
import { queryRetry } from "./query-client";
import { sameRead } from "./read-purpose";

const PART_ROWS = 50;

type IssuesRead = Omit<Query<"/api/v2/issues", "get">, "project">;

export interface DonePage {
  readonly items: readonly IssueListItemV2[];
  readonly total: number;
}

export type FactsByKey = Readonly<Record<string, PlanFacts>>;

export const doneIssuesKey = (project: string) =>
  [...projectIssuesQueryKey(project, []), "done"] as const;

const ofOneProject = {
  meta: { discardOnAccessRefusal: true },
  retry: (count: number, error: Error) => !isReadRefusal(error) && queryRetry(count, error),
};

const partsOf = (count: number): number[] =>
  Array.from({ length: Math.ceil(count / PART_ROWS) }, (_, part) => part * PART_ROWS);

async function readIssues(
  project: string,
  query: IssuesRead,
  signal: AbortSignal
): Promise<DonePage> {
  const { items, total } = await api.get(
    "/api/v2/issues",
    {},
    { ...query, project: [project] },
    { signal, trees: false }
  );
  return { items: items ?? [], total: total ?? 0 };
}

export const issueCountQuery = (project: string, statuses: readonly string[]) =>
  queryOptions({
    ...ofOneProject,
    queryKey: [...projectIssuesQueryKey(project, []), "count", ...statuses],
    queryFn: async (context) => {
      const same = sameRead();
      await boardMovesSettled(context, project);
      const { total } = await same(() =>
        readIssues(project, { limit: 0, sort: "status", status: [...statuses] }, context.signal)
      );
      return { total };
    },
  });

export const donePageQuery = (
  project: string,
  window: ClosedWindow | undefined,
  { limit, offset }: { readonly limit: number; readonly offset: number }
) =>
  queryOptions({
    ...ofOneProject,
    queryKey: [...doneIssuesKey(project), "page", windowEnds(window), limit, offset],
    queryFn: async (context): Promise<DonePage> => {
      const same = sameRead();
      await boardMovesSettled(context, project);
      const { from, to } = windowEnds(window);
      const parts = await Promise.all(
        partsOf(limit).map((start) =>
          same(() =>
            readIssues(
              project,
              {
                closed_from: from,
                closed_to: to,
                include: ["plan_facts"],
                limit: Math.min(PART_ROWS, limit - start),
                offset: offset + start,
                sort: "-closed_at",
                status: ["done"],
              },
              context.signal
            )
          )
        )
      );
      const rows = new Map(parts.flatMap(({ items }) => items.map((row) => [row.key, row])));
      return { items: [...rows.values()], total: parts[0]?.total ?? 0 };
    },
  });

export const everyDoneIssueQuery = (project: string, window: ClosedWindow | undefined) =>
  queryOptions({
    ...ofOneProject,
    meta: { ...ofOneProject.meta, readsRows: true },
    queryKey: [...doneIssuesKey(project), "every", windowEnds(window)],
    queryFn: async (context) => {
      const same = sameRead();
      await boardMovesSettled(context, project);
      const { from, to } = windowEnds(window);
      return same(() =>
        readIssueList(context, {
          closed_to: to,
          closed_from: from,
          project: [project],
          status: ["done"],
        })
      );
    },
  });

export const planFactsQuery = (project: string, keys: readonly string[]) =>
  queryOptions({
    ...ofOneProject,
    queryKey: [...doneIssuesKey(project), "facts", ...keys],
    queryFn: async ({ signal }): Promise<FactsByKey> => {
      const parts = await Promise.all(
        partsOf(keys.length).map((start) => {
          const key = keys.slice(start, start + PART_ROWS);
          return readIssues(project, { include: ["plan_facts"], key, limit: key.length }, signal);
        })
      );
      return factsOf(parts.flatMap(({ items }) => items));
    },
  });

export const factsOf = (rows: readonly IssueListItemV2[]): FactsByKey =>
  Object.fromEntries(
    rows.flatMap(({ key, plan_facts: facts }) => (facts === undefined ? [] : [[key, facts]]))
  );
