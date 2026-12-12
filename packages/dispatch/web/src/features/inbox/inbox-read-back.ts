import { hashKey, partialMatchKey, type QueryClient } from "@tanstack/react-query";

import { inboxThreadsKey, myRepliesKey } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import type { InboxRow } from "../../api/types";
import type { AskPress } from "./ask-writes";
import { inboxQuery } from "./inbox-query";

export const INBOX_NOT_REFRESHED = "The Inbox has not refreshed.";

/**
 * Whether the Inbox shows this send's outcome: the ask is absent or closed, or its thread
 * contains the reply the write returned. An Answer, or a Reply with no response body, waits for
 * removal or closure. Unrelated row changes and other replies prove nothing about this send.
 * A missing or refused read ends the wait too; a refused view stays in error until a socket
 * sends the view again.
 */
function askSendSeen(client: QueryClient, press: AskPress, replyId: string | undefined): boolean {
  const read = client.getQueryState<InboxRow[]>(inboxQuery().queryKey);
  if (read === undefined || read.status === "error") return true;
  const row = read.data?.find((row) => row.id === press.ask.id);
  return (
    row === undefined ||
    row.state !== "open" ||
    (replyId !== undefined && row.thread.replies?.some((reply) => reply.id === replyId) === true)
  );
}

/** Answers once the Inbox shows the send's outcome (`askSendSeen`), including a frame that came
 *  before the write's response supplied its reply ID. Otherwise it waits for a cache change,
 *  removal included. It reads nothing and sets no timer: `holdReadThrough` owns the bound. */
function askSendAppears(
  client: QueryClient,
  press: AskPress,
  replyId: string | undefined
): Promise<void> {
  if (askSendSeen(client, press, replyId)) return Promise.resolve();
  const { promise, resolve } = Promise.withResolvers<void>();
  const readHash = hashKey(inboxQuery().queryKey);
  const stop = client.getQueryCache().subscribe((event) => {
    if (event.query.queryHash !== readHash || !askSendSeen(client, press, replyId)) return;
    stop();
    resolve();
  });
  return promise;
}

/**
 * The read after an Inbox Send, bounded by its caller's `holdReadThrough`: the Inbox's threads
 * read again, and the other Replies reads invalidated without waiting on them. A send on an ask
 * also waits until the Inbox shows its outcome (`askSendAppears`). A Reply supplies its returned
 * comment ID; without one, a still-open row cannot prove the write appeared. If the outcome
 * never appears, the hold ends with `INBOX_NOT_REFRESHED` and clears that reason if it appears
 * later. A thread composer's Send waits on the threads alone: it has no ask row to wait on.
 */
export async function readInboxAfterSend(
  client: QueryClient,
  press?: AskPress,
  replyId?: string
): Promise<void> {
  void client.invalidateQueries({
    queryKey: myRepliesKey,
    predicate: ({ queryKey }) => !partialMatchKey(queryKey, inboxThreadsKey),
  });
  const threads = invalidateWaitingForPaused(client, inboxThreadsKey);
  if (press === undefined) return threads;
  await Promise.all([askSendAppears(client, press, replyId), threads]);
}
