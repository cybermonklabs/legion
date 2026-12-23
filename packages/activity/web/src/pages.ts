import { infiniteQueryOptions, useInfiniteQuery } from "@tanstack/react-query";
import type { ZodType } from "zod";
import type { Page, Receipt, Selection } from "../../shared/contract";
import { readActivity } from "./api";

interface Cursor {
  cursor: string;
  generation: string;
}

export function activityPageOptions<T extends { receipt: Receipt }>(
  path: string,
  schema: ZodType<T>,
  selection: Selection,
  query: Record<string, string>,
  page: (value: T) => Page<unknown>,
  enabled = true
) {
  return infiniteQueryOptions({
    queryKey: [path, selection, query],
    enabled,
    initialPageParam: null as Cursor | null,
    queryFn: ({ pageParam, signal }) =>
      readActivity(path, schema, selection, signal, { ...query, ...pageParam }),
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
