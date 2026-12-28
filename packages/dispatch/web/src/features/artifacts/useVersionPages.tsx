import { LoadingText } from "@legion/design/ui/compact";
import { useInfiniteQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import type { Version } from "../../api/types";

export function useVersionPages(
  artifactId: string,
  count: number | undefined,
  seed: readonly Version[],
  open: boolean
) {
  const paged = count !== undefined && count > seed.length;
  const query = useInfiniteQuery({
    enabled: open && paged,
    queryKey: ["artifact", artifactId, "versions"],
    queryFn: ({ pageParam }) => api.listArtifactVersions(artifactId, pageParam),
    initialPageParam: 0,
    getNextPageParam: ({ items, offset, total }) => {
      const next = offset + (items?.length ?? 0);
      return next > offset && next < total ? next : undefined;
    },
  });
  const pages = paged ? query.data?.pages : undefined;
  const versions = useMemo(() => {
    if (pages === undefined) return seed;
    const byNumber = new Map(seed.map((version) => [version.number, version]));
    for (const page of pages) {
      for (const version of page.items ?? []) byNumber.set(version.number, version);
    }
    return [...byNumber.values()].sort((left, right) => right.number - left.number);
  }, [pages, seed]);
  const more = () => {
    if (query.isFetching) return;
    if (query.hasNextPage) void query.fetchNextPage();
    else if (query.isError && pages === undefined) void query.refetch();
  };
  const afterOptions = !paged ? null : query.isFetching ? (
    <LoadingText className="px-3 py-2 text-sm" tone="inherit">Loading versions…</LoadingText>
  ) : query.isError || query.hasNextPage ? (
    <button className="min-h-11 w-full px-3 py-2 text-left text-sm" onClick={more} type="button">
      {query.isError ? "Retry loading versions" : "Load older versions"}
    </button>
  ) : null;
  return {
    afterOptions,
    onScrollEnd: paged && !query.isError && query.hasNextPage ? more : undefined,
    versions,
  };
}
