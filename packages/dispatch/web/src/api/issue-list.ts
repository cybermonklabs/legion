import type { InfiniteData, QueryClient, QueryKey } from "@tanstack/react-query";

import { ApiError, api } from "./client";
import type { Json200, Op, Query } from "./paths";
import type { DispatchEvent } from "./types";

export type IssuesPage = Json200<Op<"/api/v2/issues", "get">>;
export type ListPosition = number | { offset: number; cursor: string };
export type IssuesPages = InfiniteData<IssuesPage, ListPosition>;

export const ISSUE_LIST_PAGE_LIMIT = 100;

export const issueListsKey = ["issues-across"] as const;
export const issueRanksKey = ["issues-across-rank"] as const;
export const issuePageReadsKey = ["issues-page-live"] as const;

export type ListKey = readonly [...typeof issueListsKey, string, string, ("filtered" | "pinned")?];

export function isIssueListAccessChange(type: DispatchEvent["type"]): boolean {
  return type === "project.access_changed" || type === "access_group.changed";
}

export function discardIssueListDetails(client: QueryClient, viewer?: string): void {
  const cache = client.getQueryCache();
  for (const prefix of [issueRanksKey, issuePageReadsKey]) {
    const queryKey = viewer === undefined ? prefix : [...prefix, viewer];
    for (const query of cache.findAll({ queryKey })) {
      query.reset();
      cache.remove(query);
    }
  }
}

export function discardIssueListData(client: QueryClient): void {
  for (const query of client.getQueryCache().findAll({ queryKey: issueListsKey })) {
    query.reset();
  }
  discardIssueListDetails(client);
}

export function isIssueListRefusal(error: unknown): error is ApiError {
  return (
    error instanceof ApiError &&
    (error.status === 401 || error.status === 403 || error.status === 404 || error.status === 503)
  );
}

export function issueListCanRetry(
  client: QueryClient,
  queryKey: QueryKey,
  count: number,
  error: Error
): boolean {
  if (isIssueListRefusal(error)) return false;
  const retry = client.defaultQueryOptions({ queryKey }).retry;
  if (typeof retry === "function") return retry(count, error);
  if (typeof retry === "boolean") return retry;
  return count < (retry ?? 3);
}

export function nextIssuesOffset(page: IssuesPage): number | undefined {
  if (page.next_cursor === null) return undefined;
  const shown = (page.items ?? []).length;
  const next = page.offset + shown;
  return shown === 0 || page.total === null || next >= page.total ? undefined : next;
}

export function nextIssueListPosition(page: IssuesPage): ListPosition | undefined {
  const offset = nextIssuesOffset(page);
  if (offset === undefined || page.next_cursor === undefined || page.next_cursor === null) {
    return offset;
  }
  return { offset, cursor: page.next_cursor };
}

export function issueListPageQuery(
  limit: number,
  position: ListPosition,
  filters: Query<"/api/v2/issues", "get">
): Query<"/api/v2/issues", "get"> {
  const paging = typeof position === "number" ? { offset: position } : { cursor: position.cursor };
  return { limit, ...paging, ...filters };
}

export async function readIssuesPage(
  limit: number,
  position: ListPosition,
  filters: Query<"/api/v2/issues", "get">,
  signal: AbortSignal
): Promise<IssuesPage> {
  const page = await api.get("/api/v2/issues", {}, issueListPageQuery(limit, position, filters), { signal });
  return typeof position === "number" ? page : { ...page, offset: position.offset };
}
