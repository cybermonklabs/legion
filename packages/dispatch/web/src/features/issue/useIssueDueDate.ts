import { type IssueFieldWrite, useIssueFieldWrite } from "./useIssueFieldWrite";

export function useIssueDueDate(
  issueKey: string,
  host: string | null
): IssueFieldWrite<string | null> {
  return useIssueFieldWrite(issueKey, "due_date", host);
}
