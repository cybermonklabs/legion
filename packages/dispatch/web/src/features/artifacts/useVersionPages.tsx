import type { Version } from "@legion/contracts";
import { ListboxAction } from "@legion/design/ui";
import { useInfiniteQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { api, canReadAgain } from "../../api/client";
import { QueryError } from "../../components/QueryError";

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
    if (query.isError && !query.isFetchNextPageError) void query.refetch();
    else if (query.hasNextPage) void query.fetchNextPage();
  };
  const waits =
    query.isFetching && (pages === undefined || query.isFetchingNextPage || query.isError);
  const afterOptions = !paged ? null : waits ? (
    <p className="px-2 py-1 text-sm" role="status">
      Loading versions…
    </p>
  ) : query.isError ? (
    <>
      <div className="px-2 py-1">
        <QueryError error={query.error} message="Could not load older versions." />
      </div>
      {canReadAgain(query.error) ? (
        <ListboxAction onClick={more}>Retry loading versions</ListboxAction>
      ) : null}
    </>
  ) : query.hasNextPage ? (
    <ListboxAction onClick={more}>Load older versions</ListboxAction>
  ) : null;
  return {
    afterOptions,
    onScrollEnd: paged && !query.isError && query.hasNextPage ? more : undefined,
    versions,
  };
}
