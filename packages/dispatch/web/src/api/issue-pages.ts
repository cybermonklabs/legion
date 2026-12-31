import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import { everyRowOf } from "./list-pages";
import type { IssueSummary, IssueSummaryPage } from "./types";

export const ISSUE_PAGE_ROWS = 200;

const everyIssueRow = everyRowOf<IssueSummary>({
  keyOf: ({ key }) => key,
  meets: (last, first) =>
    last.key === first.key && last.status === first.status && last.rank === first.rank,
  noun: "issues",
  pageRows: MAX_ISSUE_PAGE_LIMIT,
  totalsMustHold: true,
});

export function everyIssue(
  readPage: (page: { limit: number; offset: number }) => Promise<IssueSummaryPage>
): Promise<IssueSummary[]> {
  return everyIssueRow(async (page) => {
    const { issues, total } = await readPage(page);
    return { items: issues, total };
  });
}
