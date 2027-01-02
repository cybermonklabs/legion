import type { RouteCount } from "./traffic";

/** The seeded issue's Spec view reads under `/api/`, in `byRoute`'s order. The sidebar
 *  reads its Inbox number with one `shape=counts` request to `/api/v2/me/inbox`, and the page
 *  reads the rows with the other. */
const PAGE_LOAD: readonly RouteCount[] = [
  { count: 3, route: "/api/v1/issues/:id/asks" },
  { count: 2, route: "/api/v1/issues/:id/decisions" },
  { count: 2, route: "/api/v1/me/documents/:id/read" },
  { count: 2, route: "/api/v2/me/inbox" },
  { count: 1, route: "/api/v1/artifacts/:id/text" },
  { count: 1, route: "/api/v1/credential-requests" },
  { count: 1, route: "/api/v1/issues/:id" },
  { count: 1, route: "/api/v1/issues/:id/comments" },
  { count: 1, route: "/api/v1/issues/:id/coverage" },
  { count: 1, route: "/api/v1/issues/:id/events" },
  { count: 1, route: "/api/v1/issues/:id/results" },
  { count: 1, route: "/api/v1/me/agents/state" },
  { count: 1, route: "/api/v1/me/replies" },
  { count: 1, route: "/api/v1/me/state" },
  { count: 1, route: "/api/v1/projects" },
  { count: 1, route: "/api/v1/projects/:id/architecture-sources" },
  { count: 1, route: "/api/v2/artifacts/:id" },
  { count: 1, route: "/api/v2/issues/:id" },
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
    loaded: "[data-issue-page] [aria-label='Requirements empty state']",
    requests: PAGE_LOAD,
  },
  query: {
    loaded: "[data-issue-page] [aria-label='Requirements empty state']",
    requests: PAGE_LOAD,
  },
};
