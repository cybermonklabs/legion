import type { IssueSummary } from "@legion/contracts";
import { issueListAnswer } from "../../__tests__/issue-list-answers";
import type { IssuePageQuery } from "../../api/issue-pages";
import { routeUrl } from "../../api/paths";

export function issuePageOf(rows: readonly IssueSummary[], query: IssuePageQuery) {
  return issueListAnswer(rows, routeUrl("/api/v2/issues", {}, query));
}
