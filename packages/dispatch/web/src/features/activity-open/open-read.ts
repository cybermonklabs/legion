import type { PageOfIssueRow } from "@legion/contracts/dispatch-api-v2";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import type { ActivityScope } from "../activity-shell/activity-address";

export const ACTIVITY_ROUTE = "/api/v2/activity";

export const OPEN_LIMIT = 200;

export function openActivityQuery(scope: ActivityScope, offset = 0) {
  return {
    by: "issue",
    from: scope.window.from,
    limit: OPEN_LIMIT,
    offset,
    project: scope.project,
    state: "open",
    ...(scope.root === "" ? {} : { root: scope.root }),
    to: scope.window.to,
  };
}

export async function readOpenPage(
  scope: ActivityScope,
  signal?: AbortSignal
): Promise<PageOfIssueRow> {
  const read = (offset: number) =>
    api.get(ACTIVITY_ROUTE, {}, openActivityQuery(scope, offset), { signal });
  const first = await read(0);
  const items = [...first.items];
  if (first.total !== null) {
    const offsets = [];
    for (let offset = OPEN_LIMIT; offset < first.total; offset += OPEN_LIMIT) offsets.push(offset);
    for (const page of await Promise.all(offsets.map(read))) items.push(...page.items);
    return { ...first, items };
  }
  let last = first;
  while (last.items.length === OPEN_LIMIT) {
    last = await read(items.length);
    items.push(...last.items);
  }
  return { ...first, items };
}

export function openPageQuery(scope: ActivityScope) {
  return queryOptions({
    enabled: scope.project !== "",
    queryFn: ({ signal }) => readOpenPage(scope, signal),
    queryKey: [
      "activity",
      "open",
      scope.project,
      scope.root,
      scope.window.from,
      scope.window.to,
    ] as const,
  });
}
