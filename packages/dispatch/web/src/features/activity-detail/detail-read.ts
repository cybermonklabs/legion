import type { PageOfIssuePullRequestV2 } from "@legion/contracts/dispatch-api-v2";
import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";
import { ApiError, api, isNoRoute, isNotOfferedYet, isReadRefusal } from "../../api/client";
import { queryRetry } from "../../api/query-client";
import type { DispatchEvent, IssueDetails } from "../../api/types";
import { ISSUE_SESSIONS_ROUTE, SESSION_ACTIVITY_ROUTE } from "./activity-contract";
import type { DetailScope } from "./detail-address";

function readQuery(scope: DetailScope) {
  return {
    from: scope.from,
    project: scope.project,
    to: scope.to,
    ...(scope.cut === "" ? {} : { cut: scope.cut }),
  };
}

function scopeKey(scope: DetailScope) {
  return [scope.project, scope.from, scope.to, scope.cut] as const;
}

export function sessionActivityQuery(id: string, scope: DetailScope) {
  return queryOptions({
    enabled: scope.project !== "",
    queryFn: ({ signal }) => api.get(SESSION_ACTIVITY_ROUTE, { id }, readQuery(scope), { signal }),
    queryKey: ["activity", "session", id, ...scopeKey(scope)] as const,
  });
}

export function issueSessionsQuery(key: string, scope: DetailScope) {
  return queryOptions({
    enabled: scope.project !== "",
    queryFn: ({ signal }) => api.get(ISSUE_SESSIONS_ROUTE, { key }, readQuery(scope), { signal }),
    queryKey: ["activity", "issue-sessions", key, ...scopeKey(scope)] as const,
  });
}

export function accessRefusal(error: unknown): error is ApiError {
  return (
    error instanceof ApiError &&
    (error.status === 403 || (error.status === 404 && !isNoRoute(error) && !isNotOfferedYet(error)))
  );
}

export function pageMoment(scope: DetailScope): string {
  const cut = Date.parse(scope.cut);
  return cut > Date.parse(scope.from) && cut < Date.parse(scope.to) ? scope.cut : scope.to;
}

export function issueMoment(scope: DetailScope): string | null {
  return scope.pinned ? pageMoment(scope) : null;
}

export function stuckWindow(scope: DetailScope) {
  return { from: scope.from, project: scope.project, to: pageMoment(scope) };
}

export function issueAtQuery(key: string | null, at: string | null) {
  return queryOptions({
    enabled: key !== null,
    queryFn: (): Promise<IssueDetails> => {
      if (key === null) throw new Error("An issue read needs the issue's key.");
      return api.getIssue(key, {
        artifacts: "documents",
        referenced_by_count: "none",
        versions: "latest",
        ...(at === null ? {} : { as_of: at }),
      });
    },
    queryKey: ["activity", "issue", key, at] as const,
    retry: (count, error) => !isReadRefusal(error) && queryRetry(count, error),
  });
}

export function issueStuckQuery(key: string, scope: DetailScope) {
  return queryOptions({
    enabled: scope.project !== "",
    queryFn: ({ signal }) =>
      api.get(
        "/api/v2/activity",
        {},
        { ...stuckWindow(scope), by: "issue", limit: 200, root: key, state: "stuck" },
        { signal }
      ),
    queryKey: ["activity", "issue-stuck", key, ...scopeKey(scope)] as const,
  });
}

const EVENTS_PAGE = 200;

export function sessionEventsQuery(issueKey: string, at: string) {
  return infiniteQueryOptions({
    enabled: issueKey !== "",
    getNextPageParam: (page: readonly DispatchEvent[]): number | undefined =>
      page.length >= EVENTS_PAGE ? page.at(-1)?.seq : undefined,
    initialPageParam: null as number | null,
    queryFn: ({ pageParam }) =>
      api.getIssueEvents(issueKey, {
        as_of: at,
        limit: EVENTS_PAGE,
        ...(pageParam === null ? { order: "desc" } : { before: pageParam }),
      }),
    queryKey: ["activity", "session-events", issueKey, at] as const,
  });
}

export function eventsReachedBack(
  pages: readonly (readonly DispatchEvent[])[],
  hasMore: boolean,
  since: number
): boolean {
  if (!hasMore) return true;
  const oldest = pages.at(-1)?.at(-1);
  return oldest !== undefined && Date.parse(oldest.created_at) < since;
}

const PULLS_PAGE = 200;

export function issuePullsQuery(key: string) {
  return infiniteQueryOptions({
    getNextPageParam: (
      page: PageOfIssuePullRequestV2,
      pages: readonly PageOfIssuePullRequestV2[]
    ): number | undefined => {
      const shown = pages.reduce((count, held) => count + (held.items?.length ?? 0), 0);
      const same = page.revision === pages[0]?.revision;
      return same && (page.items?.length ?? 0) > 0 && shown < page.total ? shown : undefined;
    },
    initialPageParam: 0 as number,
    queryFn: ({ pageParam, signal }) =>
      api.get(
        "/api/v2/issues/{key}/pull-requests",
        { key },
        { limit: PULLS_PAGE, offset: pageParam },
        { signal }
      ),
    queryKey: ["activity", "issue-pulls", key] as const,
  });
}
