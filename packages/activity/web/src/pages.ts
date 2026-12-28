import { infiniteQueryOptions, useInfiniteQuery } from "@tanstack/react-query";
import type { ZodType } from "zod";
import type { Page, Receipt, Selection } from "../../shared/contract";
import type { ReadRole } from "../../shared/page-markers";
import { readActivity } from "./api";
import { readTag } from "./query-client";

interface Cursor {
  cursor: string;
  generation: string;
}

/** Paged reads can use fixed bounds while tagging the window the reader selected. */
export function activityPageOptions<T extends { receipt: Receipt }>(
  path: string,
  schema: ZodType<T>,
  selection: Selection,
  query: Record<string, string>,
  page: (value: T) => Page<unknown>,
  readRole: ReadRole,
  enabled = true,
  tagWindow: Selection["window"] = selection.window
) {
  return infiniteQueryOptions({
    queryKey: [path, selection, query],
    enabled,
    meta: { readRole },
    initialPageParam: null as Cursor | null,
    queryFn: (context) => {
      // Load more is a press. A refetch reads every loaded page again with its page parameter, so
      // those pages take the page's role, or `refresh` once the answer is stale.
      const fetchMore = context.client.getQueryState(context.queryKey)?.fetchMeta?.fetchMore;
      return readActivity(
        path,
        schema,
        selection,
        context.signal,
        { ...query, ...context.pageParam },
        readTag(context, { window: tagWindow }, fetchMore ? "press" : undefined)
      );
    },
    getNextPageParam: (value): Cursor | null => {
      const cursor = page(value).next;
      return cursor === null ? null : { cursor, generation: value.receipt.generation };
    },
  });
}

export function useActivityPages<T extends { receipt: Receipt }>(
  ...args: Parameters<typeof activityPageOptions<T>>
) {
  return useInfiniteQuery(activityPageOptions(...args));
}
