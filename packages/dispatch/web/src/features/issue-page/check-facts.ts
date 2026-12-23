import type { CheckResult } from "../../api/types";

export const NO_PULL_REQUEST_ON_BRANCHES_REASON =
  "No pull request of the issue is on a branch the check applies to.";

export function resultRoleWords(result: CheckResult): string {
  if (result.role !== "") return result.role;
  return result.issue_key === result.check_issue_key
    ? "no role of this issue"
    : `no role of ${result.issue_key}`;
}

export function testReportReasonFact(reason: string) {
  return { draw: "text" as const, name: "test_report_reason", value: reason };
}
