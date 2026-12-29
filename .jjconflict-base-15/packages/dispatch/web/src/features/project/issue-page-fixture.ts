import type { IssueSummary, IssueSummaryPage } from "../../api/types";

export function issuePageOf(
  rows: readonly IssueSummary[],
  { limit, offset }: { readonly limit: number; readonly offset: number }
): IssueSummaryPage {
  return { issues: rows.slice(offset, offset + limit), total: rows.length, limit, offset };
}
