import type { InfiniteData, QueryClient } from "@tanstack/react-query";
import type { Json200, Op } from "../../api/paths";
import type { IssueSummary } from "../../api/types";

export type IssuesPage = Json200<Op<"/api/v2/issues", "get">>;
type ListData = InfiniteData<IssuesPage, number>;

export const issuesAcrossKey = ["issues-across", "open-rank"] as const;

export function listIssues(pages: readonly IssuesPage[]): IssueSummary[] {
  const byKey = new Map<string, IssueSummary>();
  for (const page of pages) {
    for (const issue of page.items ?? []) byKey.set(issue.key, issue);
  }
  return [...byKey.values()];
}

/** Offset pages can overlap. Replace repeated slots together so offsets and visible order both survive. */
export function listMoveCache(client: QueryClient) {
  return {
    queryKey: issuesAcrossKey,
    read: () => client.getQueryData<ListData>(issuesAcrossKey),
    rows: (snapshot: ListData) => listIssues(snapshot.pages),
    place: (snapshot: ListData, rows: readonly IssueSummary[]) => {
      const replacements = new Map(listIssues(snapshot.pages).map(({ key }, i) => [key, rows[i]]));
      const pages = snapshot.pages.map((page) =>
        page.items
          ? { ...page, items: page.items.map((issue) => replacements.get(issue.key) ?? issue) }
          : page
      );
      client.setQueryData(issuesAcrossKey, { ...snapshot, pages });
    },
    restore: (snapshot: ListData) => client.setQueryData(issuesAcrossKey, snapshot),
  };
}
