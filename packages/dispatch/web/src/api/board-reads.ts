import type { IssueStatus } from "@legion/contracts";
import { retryNoRoute } from "@legion/contracts/dispatch-api-constants";
import {
  type InfiniteData,
  infiniteQueryOptions,
  type QueryClient,
  queryOptions,
  replaceEqualDeep,
} from "@tanstack/react-query";

import { ApiError, api, notOfferedYetError } from "./client";
import type { IssuePage, IssuePageQuery } from "./issue-pages";
import { boardMovesSettled } from "./queries";
import { sameRead } from "./read-purpose";

export const BOARD_PAGE_ROWS = 50;
export type BoardCellLane = 0 | 1 | 2 | 3 | null;
export type BoardFilters = Pick<
  IssuePageQuery,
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

export type BoardClaimWarning = "refilling" | "unreachable";
export type BoardPage = Omit<IssuePage, "total"> & {
  readonly total: number;
  readonly claimWarning?: BoardClaimWarning;
};
export interface BoardCount {
  readonly total: number;
  readonly claimWarning?: BoardClaimWarning;
}

function boardPage({ items, next, total }: IssuePage): BoardPage {
  if (total === null) {
    throw new Error(
      "the Board's issue page answered no total, which only a changed_after read may"
    );
  }
  return { items, next, total };
}

export type BoardPageParam = {
  readonly next: string;
  readonly page: number;
  readonly warning?: BoardClaimWarning;
} | null;

async function readCell(
  project: string,
  filters: BoardFilters,
  { status, lane }: BoardCellAddress,
  limit: number,
  param: BoardPageParam,
  signal: AbortSignal
): Promise<BoardPage> {
  const same = sameRead();
  const read = (ask: () => Promise<IssuePage>) =>
    retryNoRoute(
      () => same(ask),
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
  const first = (claim = filters.claim) =>
    read(() =>
      api.listIssuePage(
        {
          ...filters,
          ...(claim === undefined ? {} : { claim }),
          project: [project],
          status: [status],
          ...(lane === undefined ? {} : { priority: [lane === null ? "none" : String(lane)] }),
          sort: "status",
          limit,
        },
        { signal }
      )
    );
  const next = param?.next;
  const page = () =>
    next === undefined ? first() : read(() => api.nextIssuePage(next, { signal }));
  if (param?.warning !== undefined) {
    return { ...boardPage(await page()), claimWarning: param.warning };
  }
  try {
    return boardPage(await page());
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
    return { ...boardPage(await first("unclaimed")), claimWarning: warning };
  }
}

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

export function withTotalChanged(page: BoardPage, by: number): BoardPage {
  return { ...page, total: page.total + by };
}

export function moreCardsToLoad(last: BoardPage | undefined): boolean {
  return last !== undefined && last.next !== null;
}

const startedAgain = ({ pageParams, pages }: BoardPages, index: number): boolean =>
  pages[index]?.claimWarning !== undefined && pageParams[index]?.warning === undefined;

function keepOneBoardPopulation(cached: unknown, next: unknown): unknown {
  if (hasBoardPages(next) && next.pages.length > 1) {
    // A later page may have restarted from the front after losing the roster. Drop
    // the earlier population before React Query publishes this window.
    let start = next.pages.length - 1;
    while (start > 0 && !startedAgain(next, start)) start -= 1;
    if (start > 0) {
      return replaceEqualDeep(cached, {
        pages: next.pages.slice(start),
        pageParams: [null, ...next.pageParams.slice(start + 1)],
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
      const answer = await same(() => readCell(project, filters, cell, 0, null, context.signal));
      return { total: answer.total, claimWarning: answer.claimWarning };
    },
  });
}

export function boardPageQuery(project: string, filters: BoardFilters, cell: BoardCellAddress) {
  return infiniteQueryOptions({
    queryKey: [...cellKey(project, filters, cell), "page"] as const,
    initialPageParam: null as BoardPageParam,
    structuralSharing: keepOneBoardPopulation,
    queryFn: async (context) => {
      const same = sameRead();
      await boardMovesSettled(context, project);
      return same(() =>
        readCell(project, filters, cell, BOARD_PAGE_ROWS, context.pageParam, context.signal)
      );
    },
    getNextPageParam: ({ claimWarning, next }, pages): BoardPageParam | undefined => {
      if (next === null) return undefined;
      const param = { next, page: pages.length };
      return claimWarning === undefined ? param : { ...param, warning: claimWarning };
    },
  });
}

export function cachedLanes(client: QueryClient) {
  return client
    .getQueryCache()
    .findAll({ queryKey: ["issues", "board"] })
    .flatMap(({ queryKey, state }) => {
      const [, , project, filters, status, lane, kind] = queryKey as ReturnType<
        typeof boardPageQuery
      >["queryKey"];
      if (kind !== "page" || lane === "all") return [];
      return [{ data: state.data as BoardPages | undefined, filters, lane, project, status }];
    });
}
