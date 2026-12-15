import { type IssueFieldWrite, useIssueFieldWrite } from "./useIssueFieldWrite";

/**
 * The one way the SPA writes an issue's due date (a day of the calendar, `YYYY-MM-DD`, or null to
 * clear it). The pick's write shows it on the issue detail and every list of issues until it
 * lands, and puts back the day Dispatch last confirmed where it is refused (see
 * `useIssueFieldWrite`); the Inbox draws no due date. `host` is the issue's due date as the caller
 * reads it from the issue's caches, null where the issue has none; draw `shown`.
 */
export function useIssueDueDate(
  issueKey: string,
  host: string | null
): IssueFieldWrite<string | null> {
  return useIssueFieldWrite(issueKey, "due_date", host);
}
