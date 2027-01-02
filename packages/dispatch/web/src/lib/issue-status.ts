import type { IssueStatus } from "@legion/contracts";
import { ISSUE_STATUSES } from "@legion/contracts/dispatch-tools-constants";

export const issueStatuses = ISSUE_STATUSES;
export type { IssueStatus };
export const openIssueStatuses = issueStatuses.filter((status) => status !== "done");

const statusLabels: Record<IssueStatus, string> = {
  triage: "Triage",
  icebox: "Icebox",
  backlog: "Backlog",
  todo: "Todo",
  in_progress: "In progress",
  testing: "Testing",
  needs_review: "Needs review",
  retro: "Retro",
  done: "Done",
};

export function isIssueStatus(value: string): value is IssueStatus {
  return (issueStatuses as readonly string[]).includes(value);
}

export function statusLabel(status: IssueStatus): string {
  return statusLabels[status];
}

export function statusText(status: string): string {
  return isIssueStatus(status) ? statusLabel(status) : status;
}

export function statusRank(status: string): number {
  return isIssueStatus(status) ? issueStatuses.indexOf(status) : issueStatuses.length;
}
