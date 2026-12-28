import type { InfiniteData, QueryClient } from "@tanstack/react-query";
import type { Json200, Op } from "../../api/paths";

export type IssuesPage = Json200<Op<"/api/v2/issues", "get">>;
export type ListIssue = NonNullable<IssuesPage["items"]>[number];
export type ListPosition = number | { offset: number; cursor: string };
type ListData = InfiniteData<IssuesPage, ListPosition>;

export type ListKey = readonly ["issues-across", string, string, ("filtered" | "pinned")?];

export function listIssues(pages: readonly IssuesPage[]): ListIssue[] {
  const byKey = new Map<string, ListIssue>();
  for (const page of pages) {
    for (const issue of page.items ?? []) byKey.set(issue.key, issue);
  }
  return [...byKey.values()];
}

export function listMoveCache(client: QueryClient, queryKey: ListKey) {
  const original = client.getQueryCache().find({ queryKey, exact: true });
  return {
    queryKey,
    read: () => client.getQueryData<ListData>(queryKey),
    rows: (snapshot: ListData) => listIssues(snapshot.pages),
    place: (snapshot: ListData, rows: readonly ListIssue[]) => {
      const replacements = new Map(listIssues(snapshot.pages).map(({ key }, i) => [key, rows[i]]));
      const pages = snapshot.pages.map((page) =>
        page.items
          ? { ...page, items: page.items.map((issue) => replacements.get(issue.key) ?? issue) }
          : page
      );
      client.setQueryData(queryKey, { ...snapshot, pages });
    },
    restore: (snapshot: ListData) => {
      // A refusal can arrive after the reader left or a different login opened this page.
      if (original !== undefined && client.getQueryCache().get(original.queryHash) === original) {
        client.setQueryData(queryKey, snapshot);
      }
    },
  };
}
