import type { Version } from "@legion/contracts";
import { ListboxAction } from "@legion/design/ui";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { api, canReadAgain } from "../../api/client";
import { useReadState } from "../../api/page-error";
import { QueryError } from "../../components/QueryError";
import { retryPages, useReadButton } from "../../hooks/read-button";

export function useVersionPages(
  artifactId: string,
  count: number | undefined,
  seed: readonly Version[],
  open: boolean
) {
  const client = useQueryClient();
  const paged = count !== undefined && count > seed.length;
  const queryKey = ["artifact", artifactId, "versions"];
  const query = useInfiniteQuery({
    enabled: open && paged,
    queryKey,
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
  const read = useReadState(queryKey);
  const failed = read.error !== undefined;
  const button = useReadButton({
    reads: [query],
    start: () => void (failed ? retryPages(query, client, queryKey)() : query.fetchNextPage()),
    words: {
      busy: "Loading versions…",
      idle: failed ? "Retry loading versions" : "Load older versions",
    },
  });
  const afterOptions = !paged ? null : read.kind === "loading" ? (
    <p className="px-2 py-1 text-sm" role="status">
      Loading versions…
    </p>
  ) : failed && !canReadAgain(query.error) ? (
    <div className="px-2 py-1">
      <QueryError error={query.error} message="Could not load older versions." />
    </div>
  ) : failed || query.hasNextPage ? (
    <ListboxAction {...button.props}>{button.label}</ListboxAction>
  ) : null;
  return {
    afterOptions,
    onScrollEnd:
      paged && !failed && query.hasNextPage
        ? () => {
            if (!button.out) void query.fetchNextPage();
          }
        : undefined,
    versions,
  };
}
