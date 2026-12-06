// The Evals tab's live views as a subscribe frame names them (packages/contracts DeliveryLiveView):
// one function a kind, which imports nothing of React or the query cache, so the queries that
// subscribe them (`queries.ts`) and the page's head, which subscribes the tab's first views before
// the page's code has loaded (`live-boot.ts`, dispatch://INFRA-2918), build each view one way, and
// the page's live socket can give a query the subscription the head made of the same view.
import { LEGION_CARD_SLUGS } from "../features/evals/layoutViews";
import { queryString } from "./paths";
import type { EvalsViewParams, ItemsViewParams, ProjectTimelineViewParams } from "./queries";

/** How many evals one evals view answers: the eval list's most (`evalPageMax`, api/evals.go). A
 *  kind with more is read by a second view at the next offset. */
export const EVALS_VIEW_LIMIT = 200;

/** The query of the evals view of `params` (`evalsLiveView`): the compare range, the repositories
 *  and, for a delivery view alone, the narrowing (the evals it narrows are delivery evals, plan
 *  D7a), then the kind and the page: EVALS_VIEW_LIMIT at the offset. */
function evalsQuery(params: EvalsViewParams): URLSearchParams {
  const query = new URLSearchParams();
  if (params.compare !== null) {
    query.set("compare_from", params.compare.from);
    query.set("compare_to", params.compare.to);
  }
  for (const repo of params.repos) query.append("repo", repo);
  if (params.kind === "delivery") {
    for (const [key, value] of new URLSearchParams(params.narrowing)) query.append(key, value);
  }
  query.set("kind", params.kind);
  query.set("limit", String(EVALS_VIEW_LIMIT));
  if (params.offset > 0) query.set("offset", String(params.offset));
  return query;
}

/** The evals view of `params`: the window, sent as the view's window, and the rest of
 *  `GET /api/v1/projects/{key}/evals`' query, sent as the view's query, a page of
 *  EVALS_VIEW_LIMIT at the offset. Only a delivery view carries the narrowing: the evals it
 *  narrows are delivery evals (plan D7a). */
export function evalsLiveView(params: EvalsViewParams) {
  return {
    kind: "evals",
    project: params.project,
    window: params.window,
    query: evalsQuery(params).toString(),
  } as const;
}

/** The layout view of `params`' evals view (`GET /api/v1/projects/{key}/evals-layout`): the same
 *  window and the same query, the evals view's own keys and values, which is how Dispatch finds
 *  the evals view it follows, with, for the Legion kind, the slugs of the evals the target cards
 *  draw as `card`, repeated, so each one's primary series comes whole. Every Legion layout view
 *  names the same ones, so the views the tab opens of one scope are one subscription. */
export function evalsLayoutLiveView(params: EvalsViewParams) {
  const query = evalsQuery(params);
  if (params.kind === "legion") {
    for (const slug of LEGION_CARD_SLUGS) query.append("card", slug);
  }
  return {
    kind: "evals-layout",
    project: params.project,
    window: params.window,
    query: query.toString(),
  } as const;
}

/** The items view of `params`: the window, sent as the view's window, and the rest of
 *  `GET /api/v1/projects/{key}/evals/{slug}/items`' query, sent as the view's query: the group
 *  only beside the buckets, and the offset only past the first row. */
export function itemsLiveView(params: ItemsViewParams) {
  return {
    kind: "items",
    project: params.project,
    slug: params.slug,
    window: params.window,
    query: queryString({
      compare_from: params.compare?.from,
      compare_to: params.compare?.to,
      series: params.series,
      row_kind: params.rowKind,
      row: params.row,
      repo: params.repos,
      sort: params.sort,
      source: params.sources,
      buckets: params.buckets,
      group: params.buckets === undefined ? undefined : params.group,
      limit: params.limit,
      offset: params.offset !== undefined && params.offset > 0 ? params.offset : undefined,
    }),
  } as const;
}

/** The project-timeline view of `params` that holds its `limit` newest rows. */
export function projectTimelineLiveView(params: ProjectTimelineViewParams, limit: number) {
  const query = new URLSearchParams(params.query);
  query.set("limit", String(limit));
  return {
    kind: "project-timeline",
    project: params.project,
    window: params.window,
    query: query.toString(),
  } as const;
}

/** The legion-read view of `project`: its daemon's newest read, which names nothing else. */
export function legionReadLiveView(project: string) {
  return { kind: "legion-read", project } as const;
}
