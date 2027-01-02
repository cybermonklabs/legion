import type { Version } from "@legion/contracts";
import type { PageOfVersion } from "@legion/contracts/dispatch-api-v2";
import { ListboxAction } from "@legion/design/ui";
import { type InfiniteData, type QueryClient, useInfiniteQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { api, canReadAgain } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import { QueryError } from "../../components/QueryError";

/** What a document still has to read of its versions, for a menu that lists them. */
export interface OlderVersions {
  readonly count: number;
  readonly error: Error | null;
  readonly isFetching: boolean;
  readonly more: (() => void) | undefined;
  readonly onScrollEnd: (() => void) | undefined;
}

export function MoreVersions({ older }: { readonly older: OlderVersions | undefined }): ReactNode {
  if (older === undefined) return null;
  const { error, isFetching, more } = older;
  if (isFetching) {
    return (
      <p className="px-2 py-1 text-sm" role="status">
        Loading versions…
      </p>
    );
  }
  if (error !== null && !canReadAgain(error)) {
    return (
      <div className="px-2 py-1">
        <QueryError error={error} message="Could not load older versions." />
      </div>
    );
  }
  return more === undefined ? null : (
    <ListboxAction onClick={more}>
      {error === null ? "Load older versions" : "Retry loading versions"}
    </ListboxAction>
  );
}

const versionPagesKey = (artifactId: string) => ["artifact", artifactId, "versions"] as const;

export function listNewVersion(client: QueryClient, artifactId: string, created: Version): void {
  replaceQueryData<InfiniteData<PageOfVersion>>(client, versionPagesKey(artifactId), (read) => {
    const [first, ...older] = read?.pages ?? [];
    if (read === undefined || first === undefined) return read;
    const items = first.items ?? [];
    if (items.some(({ number }) => number === created.number)) return read;
    return {
      ...read,
      pages: [{ ...first, items: [created, ...items], total: first.total + 1 }, ...older],
    };
  });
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
    queryKey: versionPagesKey(artifactId),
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
  const readMore = () => {
    if (query.isFetching) return;
    if (query.isError && !query.isFetchNextPageError) void query.refetch();
    else if (query.hasNextPage) void query.fetchNextPage();
  };
  const older: OlderVersions | undefined = paged
    ? {
        count,
        error: query.error,
        isFetching: query.isFetching,
        more: query.isError || query.hasNextPage ? readMore : undefined,
        onScrollEnd: !query.isError && query.hasNextPage ? readMore : undefined,
      }
    : undefined;
  return { older, read: paged ? query : undefined, versions };
}
