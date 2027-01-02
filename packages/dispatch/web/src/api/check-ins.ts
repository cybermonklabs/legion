import type { CheckInInput, CheckInReminderView } from "@legion/contracts/dispatch-api-v2";
import { type QueryClient, queryOptions } from "@tanstack/react-query";

import { api, type IssueCheckInPart, type WriteBounds } from "./client";
import { inboxThreadsKey } from "./queries";

export const checkInsKey = ["check-ins"] as const;
export const checkInThreadsKey = [...inboxThreadsKey, "check-ins"] as const;

export const issueCheckInQuery = (key: string) =>
  queryOptions({
    queryKey: [...checkInsKey, "issue", key],
    queryFn: () => api.getIssueCheckIn(key),
    staleTime: Infinity,
  });

export const threadRemindersQuery = (key: string, threadId: string) =>
  queryOptions({
    queryKey: [...issueCheckInQuery(key).queryKey, "reminders"],
    queryFn: () => api.getIssueCheckInReminders(key),
    select: (read): readonly CheckInReminderView[] =>
      read.reminders.filter((reminder) => reminder.thread_id === threadId),
    staleTime: Infinity,
  });

export function writeIssueCheckIn(
  key: string,
  change: CheckInInput | null,
  bounds: WriteBounds
): Promise<IssueCheckInPart> {
  return change === null
    ? api.removeIssueCheckIn(key, bounds)
    : api.putIssueCheckIn(key, change, bounds);
}

export function refreshCheckIns(client: QueryClient): Promise<unknown> {
  return Promise.all([
    client.invalidateQueries({ queryKey: checkInsKey }),
    client.invalidateQueries({ queryKey: inboxThreadsKey }),
  ]);
}
