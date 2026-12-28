import type { RouteCount } from "./traffic";

/** What the load of the seeded issue's Spec view sends under `/api/`, per route, in `byRoute`'s
 *  order: read from the test build on the browser image, twelve loads (four on one worker, eight
 *  on four), one list, and no request in the 3 s after the helper returned. */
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

/**
 * What each row of `load-settled.e2e.ts` waits for and then counts: the content its load's last
 * read draws (a selector), and every request under `/api/` the load of the seeded issue's Spec
 * view sends, per route, in `byRoute`'s order. The planted faults of `planted-faults/b6/` change
 * this file with the page: each adds one late read to the page and to its row's count, and the
 * query fault names that read's own content as its row's fact.
 */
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
