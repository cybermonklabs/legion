import type { ReferencedByCountV2, ReferencedByRowsV2 } from "@legion/contracts";
import { type InfiniteData, infiniteQueryOptions, queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import type { GraphEdge } from "../../api/types";
import { drawnKinds } from "./referenced-by-kinds";

/**
 * An issue's Referenced by list read a page at a time, where its whole read
 * (`referencesQuery`, `GET /api/v1/references?to=<the issue>`) answers every link of the issue
 * at once, which on an issue of thousands of links took seconds: the pages of one surface's rows
 * (`GET /api/v1/reference-rows`) and the count of them (`GET /api/v1/reference-row-count`), each
 * naming the kinds the list draws (`drawnKinds()`), so the server lists the rows this build draws
 * and no other. Each read is a family of its own, so no rule written for the whole read's
 * `["references", "to", …]`, which reads `node` and `edges` off every value under that prefix,
 * meets a value of another shape (`api/event-refresh.ts`, `api/corrected-post.ts`).
 */

/** Where the list is drawn: today's issue page's header, or the new page's Details, which also
 *  leaves out what the issue's own asks, comments and messages cite of it. */
export type ReferencedBySurface = "details" | "header";

/** One page of a surface's rows, as `GET /api/v1/reference-rows` answers it: its edges in
 *  `items`, the issue in `node`, each source it holds rows of with the citing nodes of all of
 *  that source's rows in `sources`, and whether the list holds rows after it in `more`. */
export type ReferencedByPage = ReferencedByRowsV2;

/** How many rows a surface's list holds, as `GET /api/v1/reference-row-count` answers it. */
export type ReferencedByCount = ReferencedByCountV2;

/** The rows a page holds: the rows a list draws at a time. */
export const REFERENCED_BY_PAGE_ROWS = 20;

/** The list both reads name: the issue, the surface, and the kinds the list draws. */
function listedBy(reference: string, surface: ReferencedBySurface) {
  const { edgeKinds, nodeKinds } = drawnKinds();
  return { kind: edgeKinds, node_kind: nodeKinds, surface, to: reference };
}

/** How many rows `surface`'s list of what references the issue `reference` names holds. Its
 *  list's read of its first page reads it (`referencedByPagesQuery`). */
export const referencedByCountQuery = (reference: string, surface: ReferencedBySurface) =>
  queryOptions({
    queryFn: () => api.getReferencedByCount(listedBy(reference, surface)),
    queryKey: ["referenced-by-count", reference, surface] as const,
  });

/** The pages of `surface`'s list of what references the issue `reference` names, read one at a
 *  time from the first: a refresh reads every page held again, in order. On the new page's
 *  Details each read of the first page reads the list's count too, joining a read of it already
 *  out, so the count the control names is never older than the rows it draws; today's header
 *  names no count and reads none. */
export const referencedByPagesQuery = (reference: string, surface: ReferencedBySurface) =>
  infiniteQueryOptions({
    getNextPageParam: (last: ReferencedByPage) =>
      last.more ? last.offset + last.limit : undefined,
    initialPageParam: 0,
    queryFn: ({ client, pageParam }) => {
      if (surface === "details" && pageParam === 0) {
        // The count's own state holds its failure, which the list reads as a count not known.
        void client
          .fetchQuery({ ...referencedByCountQuery(reference, surface), staleTime: 0 })
          .catch(() => undefined);
      }
      return api.getReferencedByPage({
        ...listedBy(reference, surface),
        limit: REFERENCED_BY_PAGE_ROWS,
        offset: pageParam,
      });
    },
    queryKey: ["referenced-by", reference, surface] as const,
  });

/** What tells one row of a list from every other: its citing node, its kind, its direction and
 *  the block of the read's node it meets. */
export function referencedByRowKey(edge: GraphEdge): string {
  return `${edge.node.kind}:${edge.node.id}:${edge.kind}:${edge.direction}:${edge.block?.id ?? ""}`;
}

type HeldEdge = NonNullable<ReferencedByPage["items"]>[number];

/** The rows of the pages held, in their order, each once: a link added before a page's offset
 *  after the page before it was read moves a row of that page onto the next, which the list then
 *  draws once, in its first place (`referencedByRowKey`). */
export function heldReferencedByRows(
  pages: InfiniteData<ReferencedByPage> | undefined
): HeldEdge[] | undefined {
  if (pages === undefined) return undefined;
  const seen = new Set<string>();
  return pages.pages.flatMap((page) =>
    (page.items ?? []).filter((edge) => {
      const key = referencedByRowKey(edge);
      if (seen.has(key)) return false;
      seen.add(key);
      return true;
    })
  );
}

/** How many citing nodes each source of the pages held has among all of its rows, the pages' and
 *  the rest, by the key the server gives it, which is the key the list groups it under
 *  (`sourceKey`): a source the end of a page cuts still links as the whole list links it. */
export function heldReferencedBySources(
  pages: InfiniteData<ReferencedByPage> | undefined
): ReadonlyMap<string, number> {
  const nodes = new Map<string, number>();
  for (const page of pages?.pages ?? []) {
    for (const source of page.sources ?? []) {
      if (!nodes.has(source.key)) nodes.set(source.key, source.nodes);
    }
  }
  return nodes;
}
