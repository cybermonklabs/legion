// The Evals tab's live views as a subscribe frame names them (packages/contracts DeliveryLiveView):
// one function a kind, which imports nothing of React or the query cache, so the queries that
// subscribe them (`queries.ts`) and the page's head, which subscribes the tab's first views before
// the page's code has loaded (`live-boot.ts`, dispatch://INFRA-2918, T33), build each view one way,
// and the page's live socket can give a query the subscription the head made of the same view.
import type { EvalsViewParams, ItemsViewParams } from "./queries";

/** How many evals one evals view answers: the eval list's most (`evalPageMax`, api/evals.go). A
 *  kind with more is read by a second view at the next offset. */
export const EVALS_VIEW_LIMIT = 200;

/** The evals view of `params`: the window, sent as the view's window, and the rest of
 *  `GET /api/v1/projects/{key}/evals`' query, sent as the view's query, a page of
 *  EVALS_VIEW_LIMIT at the offset. Only a delivery view carries the narrowing: the evals it
 *  narrows are delivery evals (plan D7a). */
export function evalsLiveView(params: EvalsViewParams) {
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
  return {
    kind: "evals",
    project: params.project,
    window: params.window,
    query: query.toString(),
  } as const;
}

/** The items view of `params`: the window, sent as the view's window, and the rest of
 *  `GET /api/v1/projects/{key}/evals/{slug}/items`' query, sent as the view's query. */
export function itemsLiveView(params: ItemsViewParams) {
  const query = new URLSearchParams();
  if (params.compare !== null) {
    query.set("compare_from", params.compare.from);
    query.set("compare_to", params.compare.to);
  }
  if (params.series !== undefined) query.set("series", params.series);
  if (params.rowKind !== undefined) query.set("row_kind", params.rowKind);
  if (params.row !== undefined) query.set("row", params.row);
  for (const repo of params.repos) query.append("repo", repo);
  if (params.sort !== undefined) query.set("sort", params.sort);
  for (const source of params.sources ?? []) query.append("source", source);
  if (params.buckets !== undefined) {
    query.set("buckets", String(params.buckets));
    if (params.group !== undefined) query.set("group", params.group);
  }
  if (params.limit !== undefined) query.set("limit", String(params.limit));
  if (params.offset !== undefined && params.offset > 0) query.set("offset", String(params.offset));
  return {
    kind: "items",
    project: params.project,
    slug: params.slug,
    window: params.window,
    query: query.toString(),
  } as const;
}

/** The legion-read view of `project`: its daemon's newest read, which names nothing else. */
export function legionReadLiveView(project: string) {
  return { kind: "legion-read", project } as const;
}
