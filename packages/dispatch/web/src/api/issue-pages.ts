import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import type { IssueSummary, IssueSummaryPage } from "./types";
import { pageSlots, wholeList } from "./whole-list";

export const ISSUE_PAGE_ROWS = 200;

export const everyIssue = wholeList<IssueSummaryPage, IssueSummary>({
  keptChanging: "The issues kept changing while they were read. Try again.",
  keyOf: ({ key }) => key,
  limit: MAX_ISSUE_PAGE_LIMIT,
  pageSlot: pageSlots(),
  rowsOf: ({ issues }) => issues,
  sameRow: (before, after) => before.status === after.status && before.rank === after.rank,
});
