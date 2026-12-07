import { hashKey, partialMatchKey, type QueryClient } from "@tanstack/react-query";

import { inboxThreadsKey, myRepliesKey } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import type { InboxRow } from "../../api/types";
import type { AskPress } from "./ask-writes";
import { inboxQuery } from "./inbox-query";

export const INBOX_NOT_REFRESHED = "The Inbox has not refreshed.";

/** The row the Inbox's read held for the ask of each Inbox Send at its press, null where it held
 *  none, by the press (`noteInboxSendPress`). A Retry is the same press made again, and notes the
 *  row as the read holds it then. */
const rowsAtPress = new WeakMap<AskPress, InboxRow | null>();

/** Notes the row the Inbox's read holds for the ask of `press`, an Inbox Send, as the press goes:
 *  the row the read after its landing waits to see move (`readInboxAfterSend`). It is taken at the
 *  press, not at the landing, because Dispatch's frame for the write can land before the write's
 *  answer does. */
export function noteInboxSendPress(client: QueryClient, press: AskPress): void {
  const rows = client.getQueryData<InboxRow[]>(inboxQuery().queryKey);
  rowsAtPress.set(press, rows?.find((row) => row.id === press.ask.id) ?? null);
}

/**
 * Whether the Inbox's read no longer holds the row it held for the ask of `press` at the press
 * (`noteInboxSendPress`): it held none then, it holds none now, it holds another row for the ask,
 * or it is in error - a refused view, whose rows the Inbox marks not current and which no frame
 * answers until a socket sends the view again. The read answers from the view's body and sends no
 * request, and each frame that lands in it keeps every row the frame did not change the very
 * object it was (`applyDelta`, and the read's structural sharing), so a row that is not the
 * press's object is one a frame, or a writer's patch, changed. The read exposes no revision of a
 * row, so the object is what is compared.
 */
function askRowMoved(client: QueryClient, press: AskPress): boolean {
  const atPress = rowsAtPress.get(press) ?? null;
  const read = client.getQueryState<InboxRow[]>(inboxQuery().queryKey);
  return (
    atPress === null ||
    read === undefined ||
    read.status === "error" ||
    read.data?.find((row) => row.id === press.ask.id) !== atPress
  );
}

/** Answers once the row of the ask of `press` has moved in the Inbox's read (`askRowMoved`): at
 *  once where it has, else at the first change of the read after which it has, its removal from
 *  the cache included. It reads nothing and sets no timer: the hold that waits on it has its own
 *  bound (`holdReadThrough`). */
function askRowMoves(client: QueryClient, press: AskPress): Promise<void> {
  if (askRowMoved(client, press)) return Promise.resolve();
  const { promise, resolve } = Promise.withResolvers<void>();
  const readHash = hashKey(inboxQuery().queryKey);
  const stop = client.getQueryCache().subscribe((event) => {
    if (event.query.queryHash !== readHash || !askRowMoved(client, press)) return;
    stop();
    resolve();
  });
  return promise;
}

/**
 * The read of the Inbox after an Inbox Send has landed, which the send's hold waits on
 * (`holdReadThrough`): the Inbox's threads read again, and the other Replies reads invalidated
 * without waiting on them; and for a send on an ask (`press`), the frame of the Inbox's view that
 * moves the ask's row, as `askRowMoves` says - Dispatch reads the view again for the write and
 * sends a frame only where the reader's rows changed. A new answer closes the ask, so its row
 * leaves; a reply on an open ask moves its last reply, so its row changes; and an ask with no row
 * at the press - an answered ask's change of answer or its reply - waits on no frame. Where no
 * frame comes, the hold's bound ends the wait with the reason the Inbox has not refreshed
 * (`INBOX_NOT_REFRESHED`). A composer's send on a thread waits on the threads alone: the thread
 * has no ask row of its own to wait on. One that cites an ask the view lists can still move that
 * ask's row, which the view's own frame carries.
 */
export async function readInboxAfterSend(client: QueryClient, press?: AskPress): Promise<void> {
  void client.invalidateQueries({
    queryKey: myRepliesKey,
    predicate: ({ queryKey }) => !partialMatchKey(queryKey, inboxThreadsKey),
  });
  const threads = invalidateWaitingForPaused(client, inboxThreadsKey);
  if (press === undefined) return threads;
  await Promise.all([askRowMoves(client, press), threads]);
}
