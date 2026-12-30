import type { Query, QueryClient } from "@tanstack/react-query";
import type { IssuesPage, IssuesPages, ListKey } from "../../api/issue-list";

export type ListIssue = NonNullable<IssuesPage["items"]>[number];

export function listIssues(pages: readonly IssuesPage[]): ListIssue[] {
  const byKey = new Map<string, ListIssue>();
  for (const page of pages) {
    for (const issue of page.items ?? []) byKey.set(issue.key, issue);
  }
  return [...byKey.values()];
}

export function listMoveCache(client: QueryClient, queryKey: ListKey) {
  const cache = client.getQueryCache();
  let original: Query | undefined;
  let placed: IssuesPages | undefined;
  return {
    queryKey,
    read: () => client.getQueryData<IssuesPages>(queryKey),
    rows: (snapshot: IssuesPages) => listIssues(snapshot.pages),
    place: (snapshot: IssuesPages, rows: readonly ListIssue[]) => {
      original = cache.find({ queryKey, exact: true });
      const replacements = new Map(listIssues(snapshot.pages).map(({ key }, i) => [key, rows[i]]));
      const pages = snapshot.pages.map((page) => {
        const items = page.items?.map((issue) => replacements.get(issue.key) ?? issue);
        return items?.some((item, index) => item !== page.items?.[index])
          ? { ...page, items }
          : page;
      });
      placed = client.setQueryData<IssuesPages>(queryKey, { ...snapshot, pages });
    },
    restore: (snapshot: IssuesPages) => {
      const current = client.getQueryData<IssuesPages>(queryKey);
      if (
        original === undefined ||
        placed === undefined ||
        current === undefined ||
        cache.get(original.queryHash) !== original
      ) {
        return;
      }

      const optimisticPages = placed.pages;
      const changed = snapshot.pages.flatMap((page, index) =>
        page === optimisticPages[index] ? [] : [{ page, index }]
      );
      if (
        changed.length === 0 ||
        changed.some(({ index }) => current.pages[index] !== optimisticPages[index])
      ) {
        return;
      }

      const pages = current.pages.slice();
      for (const { page, index } of changed) pages[index] = page;
      client.setQueryData(queryKey, { ...current, pages });
    },
  };
}
