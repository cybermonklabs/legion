import type { QueryClient, QueryKey, QueryState } from "@tanstack/react-query";

import type { IssueSummary } from "../../api/types";
import type { MoveCache } from "../rank-move/useRankMove";
import type { IssuesAcrossPageData, LoadedIssuesPage } from "./issues-across-pages";

export function distinctIssues(pages: readonly LoadedIssuesPage[]): IssueSummary[] {
  const newest = new Map<string, LoadedIssuesPage>();
  for (const page of pages) {
    for (const { key } of page.answer.items ?? []) {
      const held = newest.get(key);
      if (held === undefined || page.fetchedAt > held.fetchedAt) newest.set(key, page);
    }
  }
  return pages.flatMap((page) =>
    (page.answer.items ?? []).filter(({ key }) => newest.get(key) === page)
  );
}

export function listMoveCache(
  client: QueryClient,
  queryKey: QueryKey,
  cursors: readonly (string | null)[]
): MoveCache<LoadedIssuesPage[]> {
  return {
    queryKey,
    read: () => {
      const pages: LoadedIssuesPage[] = [];
      let next: string | null | undefined = null;
      for (const cursor of cursors) {
        if (cursor !== next) break;
        const state: QueryState<IssuesAcrossPageData> | undefined = client.getQueryState([
          ...queryKey,
          cursor,
        ]);
        if (state?.data === undefined) break;
        pages.push({ cursor, answer: state.data, fetchedAt: state.dataUpdatedAt });
        next = state.data.next_cursor;
      }
      return pages;
    },
    rows: distinctIssues,
    place: (snapshot, rows) => {
      let from = 0;
      for (const { cursor, answer, fetchedAt } of snapshot) {
        const end = from + (answer.items?.length ?? 0);
        client.setQueryData(
          [...queryKey, cursor],
          { ...answer, items: rows.slice(from, end) },
          { updatedAt: fetchedAt }
        );
        from = end;
      }
    },
    restore: (snapshot) => {
      for (const { cursor, answer, fetchedAt } of snapshot) {
        client.setQueryData([...queryKey, cursor], answer, { updatedAt: fetchedAt });
      }
    },
  };
}
