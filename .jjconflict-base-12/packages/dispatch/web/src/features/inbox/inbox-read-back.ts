import { partialMatchKey, type QueryClient } from "@tanstack/react-query";

import { inboxQuery, inboxThreadsKey, myRepliesKey } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";

export const INBOX_NOT_REFRESHED = "The Inbox has not refreshed.";

export async function readInboxAfterSend(client: QueryClient, refreshAsks = true): Promise<void> {
  void client.invalidateQueries({
    queryKey: myRepliesKey,
    predicate: ({ queryKey }) => !partialMatchKey(queryKey, inboxThreadsKey),
  });
  const threads = invalidateWaitingForPaused(client, inboxThreadsKey);
  if (!refreshAsks) return threads;
  await Promise.all([invalidateWaitingForPaused(client, inboxQuery().queryKey), threads]);
}
