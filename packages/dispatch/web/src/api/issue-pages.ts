import type { IssueSummary, IssueSummaryPage } from "@legion/contracts";
import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import { type PageRequest, pageSlots, wholeList } from "./whole-list";

export const ISSUE_PAGE_ROWS = 200;

const wholeIssueList = wholeList<IssueSummaryPage, IssueSummary>({
  keptChanging: "The issues kept changing while they were read. Try again.",
  keyOf: ({ key }) => key,
  limit: MAX_ISSUE_PAGE_LIMIT,
  pageSlot: pageSlots(),
  rowsOf: ({ issues }) => issues,
  sameRow: (before, after) => before.status === after.status && before.rank === after.rank,
});

export async function everyIssue(
  readPage: (page: PageRequest) => Promise<IssueSummaryPage>,
  signal?: AbortSignal
): Promise<IssueSummary[]> {
  return (await wholeIssueList(readPage, signal)).rows;
}
