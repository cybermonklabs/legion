import { useInfiniteQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import { useReadState } from "../../api/page-error";
import type { Version } from "../../api/types";
import { pressOfWrite, pressWriteOut } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";

export function useVersionPages(
  artifactId: string,
  count: number | undefined,
  seed: readonly Version[],
  open: boolean
) {
  const paged = count !== undefined && count > seed.length;
  const queryKey = ["artifact", artifactId, "versions"];
  const query = useInfiniteQuery({
    enabled: open && paged,
    queryKey,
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
  const read = useReadState(queryKey);
  const failed = read.error !== undefined;
  const out = query.fetchStatus !== "idle";
  const more = () => (query.hasNextPage ? query.fetchNextPage() : query.refetch());
  const afterOptions = !paged ? null : read.kind === "loading" ? (
    <p className="px-3 py-2 text-sm" role="status">
      Loading versions…
    </p>
  ) : failed || query.hasNextPage ? (
    <button
      className="min-h-11 w-full px-3 py-2 text-left text-sm refused:cursor-not-allowed refused:opacity-50"
      {...heldPress(out, () => {
        void more().finally(pressWriteOut(pressOfWrite()));
      })}
      type="button"
    >
      {out ? "Loading versions…" : failed ? "Retry loading versions" : "Load older versions"}
    </button>
  ) : null;
  return {
    afterOptions,
    onScrollEnd:
      paged && !failed && query.hasNextPage
        ? () => {
            if (!out) void more();
          }
        : undefined,
    versions,
  };
}
