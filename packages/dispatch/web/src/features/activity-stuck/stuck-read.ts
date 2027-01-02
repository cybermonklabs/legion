import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import { tableAddressGrammar } from "../../lib/page-address";
import type { ActivityScope } from "../activity-shell/activity-address";
import { ACTIVITY_ROUTE, type ActivityQuery } from "./stuck-answer";

export const STUCK_PAGE_SIZE = 50;

export const STUCK_PAGE_SIZES = [25, 50, 100] as const;

export const STUCK_TABLE = tableAddressGrammar({
  pageSize: STUCK_PAGE_SIZE,
  pageSizes: [...STUCK_PAGE_SIZES],
});

export interface StuckPaging {
  readonly page: number;
  readonly pageSize: number;
}

export function stuckActivityQuery(scope: ActivityScope, paging: StuckPaging): ActivityQuery {
  return {
    by: "issue",
    from: scope.window.from,
    limit: paging.pageSize,
    offset: paging.page * paging.pageSize,
    project: scope.project,
    state: "stuck",
    ...(scope.root === "" ? {} : { root: scope.root }),
    to: scope.window.to,
  };
}

export function stuckQuery(scope: ActivityScope, paging: StuckPaging) {
  const query = stuckActivityQuery(scope, paging);
  return queryOptions({
    enabled: scope.project !== "",
    queryFn: ({ signal }) => api.get(ACTIVITY_ROUTE, {}, query, { signal }),
    queryKey: [
      "activity",
      "stuck",
      query.project,
      query.root ?? "",
      query.from,
      query.to,
      query.limit,
      query.offset,
    ] as const,
  });
}
