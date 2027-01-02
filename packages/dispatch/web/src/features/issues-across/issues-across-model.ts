import type { IssueSummary, UpdateIssueInput } from "@legion/contracts";
import type { InfiniteData } from "@tanstack/react-query";
import { issuesAcrossKey } from "../../api/issue-query";

export interface IssuesAcrossPage {
  readonly items: readonly IssueSummary[];
  readonly offset: number;
  readonly total: number;
}
export type IssuesAcrossData = InfiniteData<IssuesAcrossPage, number>;

export const issuesAcrossListKey = (viewer: string) =>
  [...issuesAcrossKey, viewer, "open-rank"] as const;

export function nextIssuesOffset(page: IssuesAcrossPage): number | undefined {
  const next = page.offset + page.items.length;
  return page.items.length === 0 || next >= page.total ? undefined : next;
}

export function listedIssues(pages: readonly IssuesAcrossPage[]): IssueSummary[] {
  const byKey = new Map<string, IssueSummary>();
  for (const page of pages) {
    for (const issue of page.items) byKey.set(issue.key, issue);
  }
  return [...byKey.values()];
}

export interface ListMove {
  readonly rows: IssueSummary[];
  readonly input: UpdateIssueInput;
}

export function planListMove(
  shown: readonly IssueSummary[],
  key: string,
  to: number
): ListMove | undefined {
  const from = shown.findIndex((issue) => issue.key === key);
  const moved = shown[from];
  const neighbour = shown[to];
  if (moved === undefined || neighbour === undefined || to === from) return undefined;
  const rows = shown.filter((issue) => issue.key !== key);
  rows.splice(to, 0, moved);
  return {
    rows,
    input: { rank: to < from ? { before: neighbour.key } : { after: neighbour.key } },
  };
}

export function withListOrder(
  data: IssuesAcrossData,
  rows: readonly IssueSummary[]
): IssuesAcrossData {
  const shown = listedIssues(data.pages);
  const placed = new Map(shown.map(({ key }, index) => [key, rows[index] ?? shown[index]]));
  const pages = data.pages.map((page) => ({
    ...page,
    items: page.items.map((issue) => placed.get(issue.key) ?? issue),
  }));
  return { ...data, pages };
}
