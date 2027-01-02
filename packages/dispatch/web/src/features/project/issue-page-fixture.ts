import type { IssueSummary, IssueSummaryPage } from "@legion/contracts";
import { ISSUE_PAGE_ROWS } from "../../api/issue-pages";

interface PageRequest {
  readonly limit: number;
  readonly offset: number;
}

export function issuePageOf(
  rows: readonly IssueSummary[],
  { limit, offset }: PageRequest
): IssueSummaryPage {
  return { issues: rows.slice(offset, offset + limit), total: rows.length, limit, offset };
}

export const readsWhole = ({ limit }: Pick<PageRequest, "limit">): boolean =>
  limit !== ISSUE_PAGE_ROWS;

export function pageRequests<T extends PageRequest>(pages: {
  readonly mock: { readonly calls: readonly (readonly [T])[] };
}): { readonly first: T[]; readonly whole: T[] } {
  const asked = pages.mock.calls.map(([options]) => options);
  return {
    first: asked.filter((options) => !readsWhole(options)),
    whole: asked.filter(readsWhole),
  };
}
