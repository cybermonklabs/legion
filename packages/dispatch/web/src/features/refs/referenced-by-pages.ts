import type { ReferencedByCountV2, ReferencedByRowsV2 } from "@legion/contracts";
import {
  hashKey,
  type InfiniteData,
  infiniteQueryOptions,
  type QueryClient,
  queryOptions,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useSyncExternalStore } from "react";

import { api } from "../../api/client";
import { referencedByRowKey } from "./referenced-by-keys";
import { drawnKinds } from "./referenced-by-kinds";

export type ReferencedBySurface = "details" | "header";

export type ReferencedByPage = ReferencedByRowsV2 & { readonly sent?: number };

export type ReferencedByCount = ReferencedByCountV2 & { readonly sent?: number };

export const REFERENCED_BY_PAGE_ROWS = 20;

let sends = 0;

function listedBy(reference: string, surface: ReferencedBySurface) {
  const { edgeKinds, nodeKinds } = drawnKinds();
  return { kind: edgeKinds, node_kind: nodeKinds, surface, to: reference };
}

export const referencedByCountQuery = (reference: string, surface: ReferencedBySurface) =>
  queryOptions({
    queryFn: async (): Promise<ReferencedByCount> => {
      sends += 1;
      const sent = sends;
      return { ...(await api.getReferencedByCount(listedBy(reference, surface))), sent };
    },
    queryKey: ["referenced-by-count", reference, surface] as const,
  });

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

function listedCount(client: QueryClient, reference: string): number | undefined {
  const count = client.getQueryData(referencedByCountQuery(reference, "details").queryKey);
  const first = client.getQueryData(referencedByPagesQuery(reference, "details").queryKey)
    ?.pages[0];
  if (first?.sent === undefined) return count?.count;
  return (count?.sent ?? 0) > first.sent ? count?.count : undefined;
}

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

async function readUpTo(
  asked: number,
  held: InfiniteData<ReferencedByPage> | undefined,
  next: () => Promise<InfiniteData<ReferencedByPage> | undefined>
): Promise<void> {
  let pages = held?.pages ?? [];
  let last = pages.at(-1);
  while (last?.more === true && last.offset + last.limit < asked) {
    const read = (await next().catch(() => undefined))?.pages ?? [];
    if (read.length <= pages.length) return;
    pages = read;
    last = pages.at(-1);
  }
}

export function useRefillAfterRefresh(
  reference: string,
  surface: ReferencedBySurface,
  asked: number,
  next: () => Promise<InfiniteData<ReferencedByPage> | undefined>
): void {
  const client = useQueryClient();
  const latest = useRef({ asked, next });
  latest.current = { asked, next };
  useEffect(() => {
    const { queryKey } = referencedByPagesQuery(reference, surface);
    const hash = hashKey(queryKey);
    let refreshing = false;
    let active = true;
    const stop = client.getQueryCache().subscribe((event) => {
      if (event.type !== "updated" || event.query.queryHash !== hash) return;
      const { action } = event;
      if (action.type === "fetch") {
        refreshing = action.meta?.fetchMore === undefined && event.query.state.data !== undefined;
      } else if (action.type === "error") {
        refreshing = false;
      } else if (action.type === "success" && action.manual !== true && refreshing) {
        refreshing = false;
        queueMicrotask(() => {
          if (!active) return;
          void readUpTo(latest.current.asked, client.getQueryData(queryKey), () =>
            active ? latest.current.next() : Promise.resolve(undefined)
          );
        });
      }
    });
    return () => {
      active = false;
      stop();
    };
  }, [client, reference, surface]);
}

type HeldEdge = NonNullable<ReferencedByPage["items"]>[number];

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

export interface SourceSize {
  readonly nodes: number;
  readonly rows: number;
}

export function heldReferencedBySources(
  pages: InfiniteData<ReferencedByPage> | undefined
): ReadonlyMap<string, SourceSize> {
  const sizes = new Map<string, SourceSize>();
  for (const page of pages?.pages ?? []) {
    for (const source of page.sources ?? []) {
      if (!sizes.has(source.key)) sizes.set(source.key, source);
    }
  }
  return sizes;
}
