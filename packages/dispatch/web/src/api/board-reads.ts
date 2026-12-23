import type { IssueStatus } from "@legion/contracts";
import { retryNoRoute } from "@legion/contracts/dispatch-api-constants";
import type { PageOfIssueSummary } from "@legion/contracts/dispatch-api-v2";
import { type InfiniteData, infiniteQueryOptions, queryOptions } from "@tanstack/react-query";

import { ApiError, api, notOfferedYetError } from "./client";
import type { Query } from "./paths";
import { boardMovesSettled } from "./queries";

export const BOARD_PAGE_ROWS = 50;
export type BoardCellLane = 0 | 1 | 2 | 3 | null;
export type BoardFilters = Pick<
  Query<"/api/v2/projects/{key}/issues", "get">,
  "claim" | "label" | "open_asks" | "q" | "roots" | "unread"
>;

export interface BoardCellAddress {
  readonly status: IssueStatus;
  readonly lane?: BoardCellLane;
}

export interface BoardReadScope {
  readonly project: string;
  readonly filters: BoardFilters;
  readonly lanes: boolean;
}

export const boardProjectKey = (project: string) => ["issues", "board", project] as const;

export const boardFilterKey = (project: string, filters: BoardFilters) =>
  [...boardProjectKey(project), filters] as const;

const cellKey = (project: string, filters: BoardFilters, { status, lane }: BoardCellAddress) =>
  [...boardFilterKey(project, filters), status, lane === undefined ? "all" : lane] as const;

function readCell(
  project: string,
  filters: BoardFilters,
  { status, lane }: BoardCellAddress,
  limit: number,
  offset: number,
  signal: AbortSignal
) {
  const attempt = () =>
    api.get(
      "/api/v2/projects/{key}/issues",
      { key: project },
      {
        ...filters,
        status: [status],
        ...(lane === undefined ? {} : { priority: [lane === null ? "none" : String(lane)] }),
        limit,
        offset,
      },
      { signal }
    );
  return retryNoRoute(
    attempt,
    (error) => {
      if (
        !(error instanceof ApiError) ||
        error.status !== 400 ||
        error.code !== "QUERY_KEY_UNKNOWN"
      ) {
        return false;
      }
      const key = error.body.key;
      return typeof key === "string" && key !== "label" && Object.hasOwn(filters, key);
    },
    { signal, exhausted: notOfferedYetError }
  );
}

export type BoardPages = InfiniteData<PageOfIssueSummary, number>;

export function boardCountQuery(project: string, filters: BoardFilters, cell: BoardCellAddress) {
  return queryOptions({
    queryKey: [...cellKey(project, filters, cell), "count"] as const,
    queryFn: async (context) => {
      await boardMovesSettled(context, project);
      const answer = await readCell(project, filters, cell, 1, 0, context.signal);
      return answer.total;
    },
  });
}

export function boardPageQuery(project: string, filters: BoardFilters, cell: BoardCellAddress) {
  return infiniteQueryOptions({
    queryKey: [...cellKey(project, filters, cell), "page"] as const,
    initialPageParam: 0,
    queryFn: async (context) => {
      await boardMovesSettled(context, project);
      return readCell(project, filters, cell, BOARD_PAGE_ROWS, context.pageParam, context.signal);
    },
    getNextPageParam: ({ limit, offset, total }) => {
      const next = offset + limit;
      return next < total ? next : undefined;
    },
  });
}
