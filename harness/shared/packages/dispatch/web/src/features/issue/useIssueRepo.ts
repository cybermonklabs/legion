import { type IssueFieldWrite, useIssueFieldWrite } from "./useIssueFieldWrite";

export function useIssueRepo(
  issueKey: string,
  host: string | null
): IssueFieldWrite<string | null> {
  return useIssueFieldWrite(issueKey, "repo", host);
}
