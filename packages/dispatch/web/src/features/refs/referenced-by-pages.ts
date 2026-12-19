import type { ReferencedByCountV2, ReferencedByRowsV2 } from "@legion/contracts";
import {
  hashKey,
  type InfiniteData,
  infiniteQueryOptions,
  type QueryClient,
  queryOptions,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useSyncExternalStore } from "react";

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
 *  that source's rows in `sources`, and whether the list holds rows after it in `more`. A first
 *  page of the new page's Details also holds the number its read took as it was sent (`sent`),
 *  which tells a count read sent after it from one sent before it (`listedCount`). */
export type ReferencedByPage = ReferencedByRowsV2 & { readonly sent?: number };

/** How many rows a surface's list holds, as `GET /api/v1/reference-row-count` answers it, with
 *  the number its read took as it was sent (`sent`). */
export type ReferencedByCount = ReferencedByCountV2 & { readonly sent?: number };

/** The rows a page holds: the rows a list draws at a time. */
export const REFERENCED_BY_PAGE_ROWS = 20;

/** The number the last read of a list's first page or of its count took as it was sent: each
 *  takes the next, so of two such reads the one sent later holds the higher number. */
let sends = 0;

/** The list both reads name: the issue, the surface, and the kinds the list draws. */
function listedBy(reference: string, surface: ReferencedBySurface) {
  const { edgeKinds, nodeKinds } = drawnKinds();
  return { kind: edgeKinds, node_kind: nodeKinds, surface, to: reference };
}

/** How many rows `surface`'s list of what references the issue `reference` names holds. Its
 *  list's read of its first page reads it (`referencedByPagesQuery`). */
export const referencedByCountQuery = (reference: string, surface: ReferencedBySurface) =>
  queryOptions({
    queryFn: async (): Promise<ReferencedByCount> => {
      sends += 1;
      const sent = sends;
      return { ...(await api.getReferencedByCount(listedBy(reference, surface))), sent };
    },
    queryKey: ["referenced-by-count", reference, surface] as const,
  });

/** Reads the count of the list whose first page's read took the number `sent`, so that the list
 *  has a count read sent after that page's: it joins a count read already out, as `fetchQuery`
 *  does, and where that read was sent before the page's (its answer holds a lower number, or it
 *  failed), it sends one more. Not `refetchQueries`, which passes by a query whose observers are
 *  all disabled, as Details' hold on the count is (`IssueMargin.tsx`). A count read this sends
 *  and that fails is not sent again: the count's own state holds its failure, which the list
 *  reads as a count not known. */
async function readCountAfter(
  client: QueryClient,
  reference: string,
  surface: ReferencedBySurface,
  sent: number
): Promise<void> {
  const count = referencedByCountQuery(reference, surface);
  const joined = client.getQueryState(count.queryKey)?.fetchStatus !== "idle";
  const answer = await client.fetchQuery({ ...count, staleTime: 0 }).catch(() => undefined);
  if (!joined || (answer?.sent ?? 0) > sent) return;
  await client.fetchQuery({ ...count, staleTime: 0 }).catch(() => undefined);
}

/** The pages of `surface`'s list of what references the issue `reference` names, read one at a
 *  time from the first: a refresh reads every page held again, in order. On the new page's
 *  Details each read of the first page takes the next number as it is sent, and then reads the
 *  list's count (`readCountAfter`), so the count the list names is never older than the rows it
 *  draws (`listedCount`); today's header names no count and reads none. */
export const referencedByPagesQuery = (reference: string, surface: ReferencedBySurface) =>
  infiniteQueryOptions({
    getNextPageParam: (last: ReferencedByPage) =>
      last.more ? last.offset + last.limit : undefined,
    initialPageParam: 0,
    queryFn: async ({ client, pageParam }): Promise<ReferencedByPage> => {
      const request = {
        ...listedBy(reference, surface),
        limit: REFERENCED_BY_PAGE_ROWS,
        offset: pageParam,
      };
      if (surface !== "details" || pageParam !== 0) return api.getReferencedByPage(request);
      sends += 1;
      const sent = sends;
      const page = api.getReferencedByPage(request);
      void readCountAfter(client, reference, surface, sent);
      return { ...(await page), sent };
    },
    queryKey: ["referenced-by", reference, surface] as const,
  });

/** The count the list of what references the issue `reference` names on the new page's Details,
 *  as the cache holds it: the held count where no first page is held, and else the count only
 *  where its read was sent after the first page's read, so the count never stands beside rows
 *  read after it. A first page that holds no number, one put in the cache other than by its read,
 *  takes the count as it is; a count that holds none was sent before every page. */
function listedCount(client: QueryClient, reference: string): number | undefined {
  const count = client.getQueryData(referencedByCountQuery(reference, "details").queryKey);
  const first = client.getQueryData(referencedByPagesQuery(reference, "details").queryKey)
    ?.pages[0];
  if (first?.sent === undefined) return count?.count;
  return (count?.sent ?? 0) > first.sent ? count?.count : undefined;
}

/** `listedCount`, read again at each change of the list's count or pages in the query cache:
 *  Details' control holds no observer of the pages, since one, even disabled, would keep them in
 *  the cache past their time, so it hears them change through the cache. A change of any other
 *  query is passed by: a component that renders a query new to the cache tells the cache's
 *  listeners as it renders, and a count that changed since this component last committed would
 *  then update it inside that other component's render. */
export function useListedCount(reference: string): number | undefined {
  const client = useQueryClient();
  const subscribe = useCallback(
    (changed: () => void) => {
      const reads = new Set([
        hashKey(referencedByCountQuery(reference, "details").queryKey),
        hashKey(referencedByPagesQuery(reference, "details").queryKey),
      ]);
      return client.getQueryCache().subscribe((event) => {
        if (reads.has(event.query.queryHash)) changed();
      });
    },
    [client, reference]
  );
  return useSyncExternalStore(subscribe, () => listedCount(client, reference));
}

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
