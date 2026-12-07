import { partialMatchKey, type QueryClient } from "@tanstack/react-query";

import { inboxThreadsKey, myRepliesKey } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { inboxQuery } from "./inbox-query";

export const INBOX_NOT_REFRESHED = "The Inbox has not refreshed.";

/** Refresh the existing Inbox reads once, and keep the other Replies invalidations without
 *  waiting on them. Direct Agent replies cannot change the open-ask read. */
export async function readInboxAfterSend(client: QueryClient, refreshAsks = true): Promise<void> {
  void client.invalidateQueries({
    queryKey: myRepliesKey,
    predicate: ({ queryKey }) => !partialMatchKey(queryKey, inboxThreadsKey),
  });
  const threads = invalidateWaitingForPaused(client, inboxThreadsKey);
  if (!refreshAsks) return threads;
  await Promise.all([invalidateWaitingForPaused(client, inboxQuery().queryKey), threads]);
}
