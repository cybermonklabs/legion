import { hashKey, useQueries } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { api } from "../../api/client";
import type { Json200, Op } from "../../api/paths";

export type IssuesAcrossPageData = Json200<Op<"/api/v2/issues", "get">> & {
  visible_projects?: string[];
};

export interface LoadedIssuesPage {
  cursor: string | null;
  answer: IssuesAcrossPageData;
  fetchedAt: number;
}
type Filters = Readonly<Record<string, string | string[]>>;
export const issuesAcrossPrefix = ["issues-across"] as const;
const FIRST_PAGE: readonly (string | null)[] = [null];

export function useIssuesAcrossPages(filters: Filters) {
  const queryKey = [...issuesAcrossPrefix, filters] as const;
  const identity = hashKey(queryKey);
  const [chain, setChain] = useState({ identity, cursors: FIRST_PAGE, want: 1 });
  const active = chain.identity === identity ? chain : { identity, cursors: FIRST_PAGE, want: 1 };
  const reads = useQueries({
    queries: active.cursors.map((cursor) => ({
      queryKey: [...queryKey, cursor],
      queryFn: ({ signal }: { signal: AbortSignal }) =>
        api.listIssuesAcross(filters, cursor ?? undefined, signal),
      refetchOnWindowFocus: false,
      refetchOnReconnect: false,
      retry: false,
      staleTime: Number.POSITIVE_INFINITY,
    })),
  });

  const cursors: (string | null)[] = [null];
  const pages: LoadedIssuesPage[] = [];
  for (const read of reads) {
    const index = pages.length;
    if (read.data === undefined || active.cursors[index] !== cursors[index]) break;
    pages.push({
      answer: read.data,
      cursor: cursors[index] ?? null,
      fetchedAt: read.dataUpdatedAt,
    });
    const next = read.data.next_cursor;
    if (!next || cursors.includes(next)) break;
    cursors.push(next);
  }
  const take = Math.min(cursors.length, active.want);
  const revision = JSON.stringify(cursors.slice(0, take));
  useEffect(() => {
    setChain((stored) => {
      if (stored.identity !== identity) return { identity, cursors: FIRST_PAGE, want: 1 };
      if (JSON.stringify(stored.cursors) === revision) return stored;
      return { ...stored, cursors: JSON.parse(revision) as (string | null)[] };
    });
  }, [identity, revision]);

  const next = reads[pages.length];
  const requestMore = () => {
    if (next?.isError) {
      void next.refetch();
    } else if (cursors.length > pages.length && !next?.isFetching) {
      setChain((stored) => ({ identity, cursors, want: Math.max(stored.want, cursors.length) }));
    }
  };

  return {
    cursors: active.cursors,
    first: reads[0],
    hasMore: cursors.length > pages.length,
    next,
    pages,
    queryKey,
    requestMore,
  };
}
