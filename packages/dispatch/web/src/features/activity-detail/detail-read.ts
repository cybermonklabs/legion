import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import { ISSUE_SESSIONS_ROUTE, SESSION_ACTIVITY_ROUTE } from "./activity-contract";
import type { DetailScope } from "./detail-address";

export const ISSUE_SESSIONS_LIMIT = 200;

export const SESSION_INCLUDE = "tool_calls,compactions";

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
    queryFn: ({ signal }) =>
      api.get(
        SESSION_ACTIVITY_ROUTE,
        { id },
        { ...readQuery(scope), include: SESSION_INCLUDE },
        { signal }
      ),
    queryKey: ["activity", "session", id, ...scopeKey(scope)] as const,
  });
}

export function issueSessionsQuery(key: string, scope: DetailScope) {
  return queryOptions({
    enabled: scope.project !== "",
    queryFn: ({ signal }) =>
      api.get(
        ISSUE_SESSIONS_ROUTE,
        { key },
        { ...readQuery(scope), limit: ISSUE_SESSIONS_LIMIT },
        { signal }
      ),
    queryKey: ["activity", "issue-sessions", key, ...scopeKey(scope)] as const,
  });
}

export function issueStuckQuery(key: string, scope: DetailScope) {
  return queryOptions({
    enabled: scope.project !== "",
    queryFn: ({ signal }) =>
      api.get(
        "/api/v2/activity",
        {},
        {
          by: "issue",
          from: scope.from,
          limit: 200,
          project: scope.project,
          root: key,
          state: "stuck",
          to: scope.to,
        },
        { signal }
      ),
    queryKey: ["activity", "issue-stuck", key, scope.project, scope.from, scope.to] as const,
  });
}

export function issuePullsQuery(key: string) {
  return queryOptions({
    queryFn: ({ signal }) =>
      api.get("/api/v2/issues/{key}/pull-requests", { key }, { limit: 200 }, { signal }),
    queryKey: ["activity", "issue-pulls", key] as const,
  });
}
