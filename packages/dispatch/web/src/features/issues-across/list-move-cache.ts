import type { InfiniteData, QueryClient } from "@tanstack/react-query";
import type { Json200, Op } from "../../api/paths";
import type { IssueSummary } from "../../api/types";

type IssuesAnswer = Json200<Op<"/api/v2/issues", "get">>;
export type IssuesPage = Omit<IssuesAnswer, "items" | "total"> & {
  readonly items: IssueSummary[] | null;
  readonly total: number;
};
type ListData = InfiniteData<IssuesPage, number>;

export const issuesAcrossKey = ["issues-across", "open-rank"] as const;

export function countedPage(page: IssuesAnswer): IssuesPage {
  if (page.total === null) {
    throw new Error(
      "the Issues list's page answered no total, which only a changed_after read may"
    );
  }
  return { ...page, total: page.total };
}

export function listIssues(pages: readonly IssuesPage[]): IssueSummary[] {
  const byKey = new Map<string, IssueSummary>();
  for (const page of pages) {
    for (const issue of page.items ?? []) byKey.set(issue.key, issue);
  }
  return [...byKey.values()];
}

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
