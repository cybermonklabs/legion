import { type IssueFieldWrite, useIssueFieldWrite } from "./useIssueFieldWrite";

export type IssueAssigneeWrite = IssueFieldWrite<string | null>;

export function useIssueAssignee(issueKey: string, host: string | null): IssueAssigneeWrite {
  return useIssueFieldWrite(issueKey, "assignee", host);
}
