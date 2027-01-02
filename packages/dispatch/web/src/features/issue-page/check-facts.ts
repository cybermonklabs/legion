import type { CheckResult } from "@legion/contracts";

export const NO_PULL_REQUEST_ON_BRANCHES_REASON =
  "No pull request of the issue is on a branch the check applies to.";

export const NO_GITHUB_READER_REASON =
  "Dispatch has no GitHub reader configured, so it read no repository.";

export function resultRoleWords(result: CheckResult): string {
  if (result.role !== "") return result.role;
  return result.issue_key === result.check_issue_key
    ? "no role of this issue"
    : `no role of ${result.issue_key}`;
}
