import type { IssueSummary } from "@legion/contracts";
import { type DataTag, type InfiniteData, infiniteQueryOptions } from "@tanstack/react-query";
import { issuesAcrossKey } from "../../api/issue-query";

export interface IssuesAcrossPage {
  readonly items: readonly IssueSummary[];
  readonly next: string | undefined;
  readonly total: number;
}
export type IssuesAcrossData = InfiniteData<IssuesAcrossPage>;
export type IssuesAcrossListKey = DataTag<
  readonly [...typeof issuesAcrossKey, string, "open-rank"],
  IssuesAcrossData,
  Error
>;

export const issuesAcrossList = (viewer: string) =>
  infiniteQueryOptions({
    getNextPageParam: (page: IssuesAcrossPage) => page.next,
    initialPageParam: undefined as string | undefined,
    queryKey: [...issuesAcrossKey, viewer, "open-rank"] as const,
  });

export const issuesAcrossListKey = (viewer: string): IssuesAcrossListKey =>
  issuesAcrossList(viewer).queryKey;

export function listedIssues(pages: readonly IssuesAcrossPage[]): IssueSummary[] {
  const byKey = new Map<string, IssueSummary>();
  for (const page of pages) {
    for (const issue of page.items) byKey.set(issue.key, issue);
  }
  return [...byKey.values()];
}

export type NeighbourRank =
  | { readonly before: string; readonly after?: never }
  | { readonly after: string; readonly before?: never };

export interface ListMove {
  readonly input: { readonly rank: NeighbourRank };
  readonly rows: IssueSummary[];
}

export function planListMove(
  shown: readonly IssueSummary[],
  key: string,
  rank: NeighbourRank
): ListMove | undefined {
  const neighbourKey = rank.before ?? rank.after;
  const from = shown.findIndex((issue) => issue.key === key);
  const moved: IssueSummary | undefined = shown[from];
  const rows = shown.filter((issue) => issue.key !== key);
  const beside = rows.findIndex((issue) => issue.key === neighbourKey);
  if (moved === undefined || beside < 0 || neighbourKey === key) return undefined;
  const to = rank.before === undefined ? beside + 1 : beside;
  if (to === from) return undefined;
  rows.splice(to, 0, moved);
  return { input: { rank }, rows };
}

export function withListOrder(
  data: IssuesAcrossData,
  rows: readonly IssueSummary[]
): IssuesAcrossData {
  const shown = listedIssues(data.pages);
  const placed = new Map<string, IssueSummary | undefined>(
    shown.map(({ key }, index) => [key, rows[index]])
  );
  const pages = data.pages.map((page) => ({
    ...page,
    items: page.items.map((issue) => placed.get(issue.key) ?? issue),
  }));
  return { ...data, pages };
}
