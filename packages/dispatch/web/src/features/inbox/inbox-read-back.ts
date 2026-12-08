import { partialMatchKey, type QueryClient } from "@tanstack/react-query";

import { meInboxKey, meInboxQuery, openAsksKey } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";

export const INBOX_NOT_REFRESHED = "The Inbox has not refreshed.";

/** Reads the Inbox again once and answers when the reads its rows come from have answered: the one
 *  read's Inbox answer, which lists the reader's own asks and their Reply and Agent rows, and the
 *  reads of the open asks, which list every other person's. The one read's other reads - its
 *  unread count, the Dismissed view, each owner's unread set - are read again without waiting on
 *  them. A direct Agent reply cannot change an open ask, so it reads the one read alone. */
export async function readInboxAfterSend(client: QueryClient, refreshAsks = true): Promise<void> {
  const inbox = meInboxQuery().queryKey;
  void client.invalidateQueries({
    queryKey: meInboxKey,
    predicate: ({ queryKey }) => !partialMatchKey(queryKey, inbox),
  });
  const own = invalidateWaitingForPaused(client, inbox);
  if (!refreshAsks) return own;
  await Promise.all([invalidateWaitingForPaused(client, openAsksKey), own]);
}
