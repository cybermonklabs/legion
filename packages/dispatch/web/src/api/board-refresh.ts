import type { DispatchEvent } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import {
  type BoardCount,
  type BoardFilters,
  type BoardPages,
  boardProjectKey,
} from "./board-reads";
import type { RefreshTarget } from "./query-refresh";

function holdsIssue(data: unknown, issues: ReadonlySet<string>): boolean {
  const pages = (data as BoardPages | undefined)?.pages;
  return pages?.some(({ items }) => items?.some(({ key }) => issues.has(key)) === true) === true;
}

function cachedStatus(
  client: QueryClient | undefined,
  project: string,
  key: string
): string | undefined {
  for (const [, data] of client?.getQueriesData<BoardPages | BoardCount>({
    queryKey: boardProjectKey(project),
  }) ?? []) {
    if (data === undefined || !("pages" in data)) continue;
    for (const page of data.pages) {
      const row = page.items?.find((issue) => issue.key === key);
      if (row !== undefined) return row.status;
    }
  }
  return undefined;
}

export function boardRefreshTargets(
  event: DispatchEvent,
  viewer: string | undefined
): RefreshTarget[] {
  const project = event.project;
  if (!project) return [];
  const queryKey = boardProjectKey(project);
  if (event.type === "user_state.updated") {
    if (
      event.payload.login !== viewer ||
      event.payload.changed?.includes("last_read_seq") === false
    )
      return [];
    return [
      { queryKey, when: (_data, query) => (query.queryKey[3] as BoardFilters).unread === true },
    ];
  }

  const key = event.issue_key;
  if (!key) return [];
  const written =
    event.type === "issue.updated" ||
    event.type === "issue.closed" ||
    event.type === "issue.created";
  const claimChanged = event.type === "issue.claimed" || event.type === "issue.released";
  const askChanged =
    event.type === "ask.opened" || event.type === "ask.answered" || event.type === "ask.resolved";
  const changes = written ? event.payload.changed : undefined;
  const status = written || claimChanged ? event.payload.status : undefined;
  const movesStatus =
    event.type === "issue.closed" || (written && changes?.includes("status") === true);
  const priorityChanged =
    written &&
    (changes === undefined ||
      changes.some(
        (field) =>
          field === "priority" ||
          field === "parent" ||
          field === "resolved_priority" ||
          field === "priority_from"
      ));
  const touched = new Set([
    key,
    ...(written || claimChanged ? (event.payload.ancestors ?? []) : []),
  ]);

  return [
    {
      queryKey,
      when: (data, query, client) => {
        if (holdsIssue(data, touched)) return true;
        const [, , , params, cellStatus, lane] = query.queryKey;
        const filters = params as BoardFilters;
        if (priorityChanged && lane !== "all") return true;
        if (
          !written &&
          !(claimChanged && filters.claim === "takeable") &&
          !(askChanged && filters.open_asks) &&
          !filters.unread
        )
          return false;
        if (status === undefined || cellStatus === status) return true;
        if (!movesStatus) return false;
        const was = cachedStatus(client, project, key);
        return was === undefined || cellStatus === was;
      },
    },
  ];
}
