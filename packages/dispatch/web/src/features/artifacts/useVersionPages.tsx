import type { Version } from "@legion/contracts";
import { ListboxAction } from "@legion/design/ui";
import { useInfiniteQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { api, canReadAgain } from "../../api/client";
import { QueryError } from "../../components/QueryError";

export interface OlderVersions {
  readonly afterOptions: ReactNode;
  readonly count: number;
  readonly onScrollEnd: (() => void) | undefined;
}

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
    queryFn: ({ pageParam, signal }) => api.listArtifactVersions(artifactId, pageParam, signal),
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
    <p className="px-2 py-1 text-sm" role="status">
      Loading versions…
    </p>
  ) : query.isError && !canReadAgain(query.error) ? (
    <div className="px-2 py-1">
      <QueryError error={query.error} message="Could not load older versions." />
    </div>
  ) : query.isError || query.hasNextPage ? (
    <ListboxAction onClick={more}>
      {query.isError ? "Retry loading versions" : "Load older versions"}
    </ListboxAction>
  ) : null;
  return {
    afterOptions,
    onScrollEnd: paged && !query.isError && query.hasNextPage ? more : undefined,
    read: paged ? query : undefined,
    versions,
  };
}
