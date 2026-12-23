import type { RouteCount } from "./traffic";

const PAGE_LOAD: readonly RouteCount[] = [
  { count: 2, route: "/api/v1/issues/:id/asks" },
  { count: 2, route: "/api/v1/me/replies" },
  { count: 1, route: "/api/v1/artifacts/:id/blocks" },
  { count: 1, route: "/api/v1/credential-requests" },
  { count: 1, route: "/api/v1/issues/:id" },
  { count: 1, route: "/api/v1/issues/:id/comments" },
  { count: 1, route: "/api/v1/issues/:id/coverage" },
  { count: 1, route: "/api/v1/issues/:id/decisions" },
  { count: 1, route: "/api/v1/issues/:id/messages" },
  { count: 1, route: "/api/v1/issues/:id/results" },
  { count: 1, route: "/api/v1/issues/:id/subscribers" },
  { count: 1, route: "/api/v1/me/agents/state" },
  { count: 1, route: "/api/v1/me/asks/waiting-count" },
  { count: 1, route: "/api/v1/me/state" },
  { count: 1, route: "/api/v1/projects" },
  { count: 1, route: "/api/v1/projects/:id/architecture-sources" },
  { count: 1, route: "/api/v1/reference-targets" },
];

export const LOAD_SETTLED_EXPECTED: Record<
  "notification" | "query",
  { loaded: string; requests: readonly RouteCount[] }
> = {
  notification: {
    loaded: "[data-testid=issue-column]",
    requests: PAGE_LOAD,
  },
  query: {
    loaded: "[data-testid=issue-column]",
    requests: PAGE_LOAD,
  },
};
