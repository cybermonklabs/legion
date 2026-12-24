import type { InfiniteData, QueryClient } from "@tanstack/react-query";

import type { Json200, Op } from "../../api/paths";
import type { IssueSummary } from "../../api/types";
import type { MoveCache } from "../rank-move/useRankMove";

export type IssuesAcrossPageData = Json200<Op<"/api/v2/issues", "get">>;
type LoadedPages = InfiniteData<IssuesAcrossPageData, string | undefined>;

export const openRankedIssuesKey = ["issues-across", "open-rank"] as const;

export function distinctIssues(data: LoadedPages | undefined): IssueSummary[] {
  const byKey = new Map<string, IssueSummary>();
  for (const page of data?.pages ?? []) {
    for (const issue of page.items ?? []) byKey.set(issue.key, issue);
  }
  return [...byKey.values()];
}

export function listMoveCache(client: QueryClient): MoveCache<LoadedPages> {
  const queryKey = openRankedIssuesKey;
  return {
    queryKey,
    read: () => client.getQueryData<LoadedPages>(queryKey),
    rows: distinctIssues,
    place: (snapshot, rows) => {
      let from = 0;
      const pages = snapshot.pages.map((page) => {
        const end = from + (page.items?.length ?? 0);
        const items = rows.slice(from, end);
        from = end;
        return { ...page, items };
      });
      client.setQueryData<LoadedPages>(queryKey, { ...snapshot, pages });
    },
    restore: (snapshot) => client.setQueryData<LoadedPages>(queryKey, snapshot),
  };
}
