import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import type { ActivityScope } from "../activity-shell/activity-address";
import { ACTIVITY_ROUTE, type ActivityQuery } from "./stuck-answer";

export const STUCK_LIMIT = 200;

export function stuckActivityQuery(scope: ActivityScope, offset = 0): ActivityQuery {
  return {
    by: "issue",
    from: scope.window.from,
    limit: STUCK_LIMIT,
    offset,
    project: scope.project,
    state: "stuck",
    ...(scope.root === "" ? {} : { root: scope.root }),
    to: scope.window.to,
  };
}

export function stuckQuery(scope: ActivityScope, offset = 0) {
  const query = stuckActivityQuery(scope, offset);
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
      query.offset,
    ] as const,
  });
}
