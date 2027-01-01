import type { IssueStatus } from "@legion/contracts";
import { retryNoRoute } from "@legion/contracts/dispatch-api-constants";
import type { IssueListPageV2 } from "@legion/contracts/dispatch-api-v2";
import {
  type InfiniteData,
  infiniteQueryOptions,
  type QueryClient,
  queryOptions,
  replaceEqualDeep,
} from "@tanstack/react-query";

import { ApiError, api, notOfferedYetError } from "./client";
import type { Query } from "./paths";
import { boardMovesSettled } from "./queries";
import { sameRead } from "./read-purpose";
import type { IssueSummary } from "./types";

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

type BoardPageKey = readonly [...ReturnType<typeof cellKey>, "page"];

const boardPageKey = (project: string, filters: BoardFilters, cell: BoardCellAddress) =>
  [...cellKey(project, filters, cell), "page"] as const;

export type BoardClaimWarning = "refilling" | "unreachable";
export type BoardPage = Omit<IssueListPageV2, "items" | "total"> & {
  readonly items: IssueSummary[] | null;
  readonly total: number;
  readonly claimWarning?: BoardClaimWarning;
};
export interface BoardCount {
  readonly total: number;
  readonly claimWarning?: BoardClaimWarning;
}

function boardPage(page: IssueListPageV2): BoardPage {
  if (page.total === null) {
    throw new Error(
      "the Board's issue page answered no total, which only a changed_after read may"
    );
  }
  return { ...page, total: page.total };
}

async function readCell(
  project: string,
  filters: BoardFilters,
  { status, lane }: BoardCellAddress,
  limit: number,
  offset: number,
  signal: AbortSignal,
  fallback?: BoardClaimWarning
): Promise<BoardPage> {
  const same = sameRead();
  const attempt = (claim = filters.claim, start = offset) =>
    same(() =>
      api.get(
        "/api/v2/projects/{key}/issues",
        { key: project },
        {
          ...filters,
          ...(claim === undefined ? {} : { claim }),
          status: [status],
          ...(lane === undefined ? {} : { priority: [lane === null ? "none" : String(lane)] }),
          limit,
          offset: start,
        },
        { signal }
      )
    );
  const read = (claim = filters.claim, start = offset) =>
    retryNoRoute(
      () => attempt(claim, start),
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
  if (fallback !== undefined) {
    return { ...boardPage(await read("unclaimed")), claimWarning: fallback };
  }
  try {
    return boardPage(await read());
  } catch (error) {
    if (filters.claim !== "takeable" || !(error instanceof ApiError) || error.status !== 503) {
      throw error;
    }
    const warning =
      error.code === "ENVOY_REFILLING"
        ? "refilling"
        : error.code === "ENVOY_UNAVAILABLE"
          ? "unreachable"
          : undefined;
    if (warning === undefined) throw error;
    return { ...boardPage(await read("unclaimed", 0)), claimWarning: warning };
  }
}

export type BoardPageParam =
  | number
  | { readonly offset: number; readonly warning: BoardClaimWarning };
export type BoardPages = InfiniteData<BoardPage, BoardPageParam>;

function hasBoardPages(value: unknown): value is BoardPages {
  return (
    typeof value === "object" &&
    value !== null &&
    "pages" in value &&
    Array.isArray(value.pages) &&
    "pageParams" in value &&
    Array.isArray(value.pageParams)
  );
}

export function boardReadIsFallback(data: unknown): boolean {
  if (hasBoardPages(data)) return data.pages.at(-1)?.claimWarning !== undefined;
  return (data as BoardCount | undefined)?.claimWarning !== undefined;
}

function keepOneBoardPopulation(cached: unknown, next: unknown): unknown {
  if (hasBoardPages(next) && next.pages.length > 1) {
    // A later page may have restarted from zero after losing the roster. Drop
    // the earlier population before React Query publishes this window.
    let start = next.pages.length - 1;
    while (start > 0 && next.pages[start]?.offset !== 0) start -= 1;
    if (start > 0) {
      return replaceEqualDeep(cached, {
        pages: next.pages.slice(start),
        pageParams: [0, ...next.pageParams.slice(start + 1)],
      });
    }
  }
  return replaceEqualDeep(cached, next);
}

export function boardCountQuery(project: string, filters: BoardFilters, cell: BoardCellAddress) {
  return queryOptions({
    queryKey: [...cellKey(project, filters, cell), "count"] as const,
    queryFn: async (context): Promise<BoardCount> => {
      const same = sameRead();
      await boardMovesSettled(context, project);
      const answer = await same(() => readCell(project, filters, cell, 1, 0, context.signal));
      return { total: answer.total, claimWarning: answer.claimWarning };
    },
  });
}

export function boardPageQuery(project: string, filters: BoardFilters, cell: BoardCellAddress) {
  return infiniteQueryOptions({
    queryKey: boardPageKey(project, filters, cell),
    initialPageParam: 0 as BoardPageParam,
    structuralSharing: keepOneBoardPopulation,
    queryFn: async (context) => {
      const same = sameRead();
      await boardMovesSettled(context, project);
      const param = context.pageParam;
      const [offset, warning] = typeof param === "number" ? [param] : [param.offset, param.warning];
      return same(() =>
        readCell(project, filters, cell, BOARD_PAGE_ROWS, offset, context.signal, warning)
      );
    },
    getNextPageParam: ({ limit, offset, total, claimWarning }): BoardPageParam | undefined => {
      const next = offset + limit;
      if (next >= total) return undefined;
      return claimWarning === undefined ? next : { offset: next, warning: claimWarning };
    },
  });
}

export interface CachedLane {
  readonly data: BoardPages | undefined;
  readonly lane: BoardCellLane;
  readonly sibling: (lane: BoardCellLane) => BoardPageKey;
}

export function cachedLanes(client: QueryClient): CachedLane[] {
  return client
    .getQueryCache()
    .findAll({ queryKey: ["issues", "board"] })
    .flatMap(({ queryKey, state }) => {
      const [, , project, filters, status, lane, kind] = queryKey as BoardPageKey;
      if (kind !== "page" || lane === "all") return [];
      return [
        {
          data: state.data as BoardPages | undefined,
          lane,
          sibling: (other: BoardCellLane) =>
            boardPageKey(project, filters, { lane: other, status }),
        },
      ];
    });
}
