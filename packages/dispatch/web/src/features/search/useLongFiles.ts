import type { LongFileSearchResults, SearchResult } from "@legion/contracts/dispatch-api-v2";
import { useInfiniteQuery } from "@tanstack/react-query";
import { api, isNotOfferedYet } from "../../api/client";
import type { Query } from "../../api/paths";
import { pageRetry } from "../../api/query-client";

export type LongFilesRequest = Omit<
  Query<"/api/v2/long-file-search-results", "get">,
  "limit" | "offset" | "q"
>;

export interface LongFiles {
  readonly failed: boolean;
  readonly fileBytes: number | undefined;
  readonly filling: boolean;
  readonly more: (() => void) | undefined;
  readonly pages: readonly SearchResult[][];
  readonly reading: boolean;
  readonly readingMore: boolean;
  readonly timedOut: boolean;
}

export function useLongFiles({
  enabled,
  request,
  words,
}: {
  readonly enabled: boolean;
  readonly request: LongFilesRequest;
  readonly words: string;
}): LongFiles {
  const read = useInfiniteQuery({
    enabled,
    getNextPageParam: ({ items, offset, total, total_capped }: LongFileSearchResults) => {
      const found = items?.length ?? 0;
      const next = offset + found;
      return found > 0 && (next < total || total_capped === true) ? next : undefined;
    },
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) =>
      api.searchLongFiles(words, { ...request, offset: pageParam }, { signal }),
    queryKey: ["long-files", words, request],
    refetchOnWindowFocus: false,
    retry: pageRetry,
  });
  const answers = enabled ? (read.data?.pages ?? []) : [];
  const listed = new Set<string>();
  const pages = answers.map(({ items }) =>
    (items ?? []).filter(({ id }) => {
      if (listed.has(id)) return false;
      listed.add(id);
      return true;
    })
  );
  const readingMore = read.isFetchingNextPage;
  return {
    failed:
      enabled &&
      !readingMore &&
      (read.isLoadingError || read.isFetchNextPageError) &&
      !isNotOfferedYet(read.error),
    fileBytes: answers.at(-1)?.file_bytes_searched,
    filling: answers.some(({ filling }) => filling),
    more:
      enabled && read.hasNextPage
        ? () => {
            if (!readingMore) void read.fetchNextPage();
          }
        : undefined,
    pages,
    reading: read.isLoading,
    readingMore,
    timedOut: answers.some(({ state }) => state === "timed_out"),
  };
}
