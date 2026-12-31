import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import { everyRow, type MovingList, pageSlots } from "./every-row";
import type { IssueSummary, IssueSummaryPage } from "./types";

export const ISSUE_PAGE_ROWS = 200;

const ISSUES: MovingList<IssueSummary> = {
  keyOf: ({ key }) => key,
  meets: (last, first) =>
    last.key === first.key && last.status === first.status && last.rank === first.rank,
  noun: "issues",
  slot: pageSlots(),
  totalsMustHold: true,
};

export function everyIssue(
  readPage: (page: { limit: number; offset: number }) => Promise<IssueSummaryPage>
): Promise<IssueSummary[]> {
  return everyRow(async (offset) => {
    const { issues, total } = await readPage({ limit: MAX_ISSUE_PAGE_LIMIT, offset });
    return { items: issues, total };
  }, ISSUES);
}
