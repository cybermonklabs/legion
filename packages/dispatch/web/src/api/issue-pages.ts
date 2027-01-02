import type { IssueSummary, IssueSummaryPage } from "@legion/contracts";
import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import type { IssueListPageV2 } from "@legion/contracts/dispatch-api-v2";
import { type PageRequest, pageSlots, wholeList } from "./whole-list";

export const ISSUE_PAGE_ROWS = 200;

type ReadIssuePage = (page: PageRequest) => Promise<IssueSummaryPage>;

const issueListOf = (pageSlot?: ReturnType<typeof pageSlots>) =>
  wholeList<IssueSummaryPage, IssueSummary>({
    keptChanging: "The issues kept changing while they were read. Try again.",
    keyOf: ({ key }) => key,
    limit: MAX_ISSUE_PAGE_LIMIT,
    pageSlot,
    rowsOf: ({ issues }) => issues,
    sameRow: (before, after) => before.status === after.status && before.rank === after.rank,
  });

const inSharedSlots = issueListOf(pageSlots());
const inOwnSlots = issueListOf();

export async function everyIssue(readPage: ReadIssuePage): Promise<IssueSummary[]> {
  return (await inSharedSlots(readPage)).rows;
}

export async function everyIssueInOwnSlots(readPage: ReadIssuePage): Promise<IssueSummary[]> {
  return (await inOwnSlots(readPage)).rows;
}

export function issuePage({
  items,
  limit,
  offset,
  total,
}: IssueListPageV2): IssueSummaryPage {
  if (total === null) throw new Error("The issue list did not report a total.");
  return { issues: items ?? [], limit, offset, total };
}
