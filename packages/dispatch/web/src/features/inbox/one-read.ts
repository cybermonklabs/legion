/**
 * The one Inbox read, `GET /api/v2/me/inbox`, as the Inbox draws it. Its answer lists entries of
 * two kinds: an ask entry carries the ask as `GET /api/v1/inbox` lists it, its thread included,
 * and a thread entry carries the Reply or Agent row `GET /api/v1/me/replies` lists. The Inbox
 * keeps its two halves - the asks (`inboxQuery`) and the threads (`inboxThreadsQuery`) - in the
 * shapes those reads answered, which the card's call sites, the writes' optimistic edits and the
 * refresh rules' row tests read.
 *
 * Nothing here is a hook or reads a query, so `api/queries.ts` reads it.
 */

import type { MeInbox, MeInboxCounts } from "@legion/contracts/dispatch-api-v2";

import type { MyInboxRead } from "../../api/client";
import type { InboxRow, MyRepliesResponse, MyReplyRow } from "../../api/types";
import { EVERYONE_FILTER_VALUE, UNASSIGNED_FILTER_VALUE } from "./sections";

/** `waiting_on`'s default: the asks waiting on the reader. */
export const INBOX_WAITING_ON_ME = "me";

/** `waiting_on` for every open ask the reader can see, which the page then narrows itself. */
export const INBOX_WAITING_ON_ANYONE = "anyone";

/** The asks an answer lists, each with its thread, in the read's own order. */
export function inboxAsksOf(answer: MeInbox): InboxRow[] {
  const asks: InboxRow[] = [];
  for (const entry of answer.items ?? []) {
    // The ask entry's shape is the `GET /api/v1/inbox` item's, field for field (the read's
    // contract, `TestMeInboxAskEntriesEqualTheInboxRead`); the two documents type it apart.
    if (entry.kind === "ask" && entry.ask != null) asks.push(entry.ask as unknown as InboxRow);
  }
  return asks;
}

/** `read` with its ask entries taken out: the answer for a person who waits on nothing, whose
 *  threads and counts are still the reader's own. */
export function withoutAsks(read: MyInboxRead): MyInboxRead {
  const items = (read.answer.items ?? []).filter((entry) => entry.kind !== "ask");
  return { ...read, answer: { ...read.answer, items, total: items.length } };
}

/** The Reply and Agent rows an answer lists, newest write first, as one unpaged page of the
 *  threads read (`GET /api/v1/me/replies?state=inbox`) would answer them. */
export function inboxThreadsOf({ answer, asOf }: MyInboxRead): MyRepliesResponse {
  const rows: MyReplyRow[] = [];
  for (const entry of answer.items ?? []) {
    // The thread entry's row is the threads read's row (`TestMeInboxThreadEntriesEqualTheThreadsRead`).
    if (entry.kind === "thread" && entry.thread != null) {
      rows.push(entry.thread as unknown as MyReplyRow);
    }
  }
  return {
    as_of: asOf,
    limit: rows.length,
    offset: 0,
    rows,
    total: rows.length,
  };
}

/**
 * Whose asks the one read answers for the Inbox's Assignee choice (`assignees`, the address's
 * `?assignee=`; undefined for no choice): no choice, or the reader alone, reads `me`; one other
 * person reads that person; Everyone (the empty choice), two people or more, or `unassigned`
 * reads `anyone`, and the page keeps the rows of the chosen people (`inAssigneeFilter`). The
 * threads and the counts are the reader's own whichever it reads.
 */
export function inboxWaitingOn(
  assignees: readonly string[] | undefined,
  viewer: string | undefined
): string {
  if (assignees === undefined) return INBOX_WAITING_ON_ME;
  const [only, ...others] = assignees;
  if (only === undefined || others.length > 0) return INBOX_WAITING_ON_ANYONE;
  if (only === viewer) return INBOX_WAITING_ON_ME;
  if (only === UNASSIGNED_FILTER_VALUE || only === EVERYONE_FILTER_VALUE) {
    return INBOX_WAITING_ON_ANYONE;
  }
  return only;
}

/** Whether a read for `waitingOn` names one other person, so its asks are theirs alone and hold
 *  none of the reader's. */
export function readsOnePerson(waitingOn: string): boolean {
  return waitingOn !== INBOX_WAITING_ON_ME && waitingOn !== INBOX_WAITING_ON_ANYONE;
}

/** Whether the list read for `waitingOn` holds `person`'s asks: every open ask under Everyone
 *  (`anyone`), the reader's own alone on their own list (`me`), one person's alone on theirs. The
 *  Assignee panel counts a person only where it does, never with a zero the read cannot know. */
export function listHoldsAsksOf(waitingOn: string, person: string, viewer: string): boolean {
  return (
    waitingOn === INBOX_WAITING_ON_ANYONE ||
    person === waitingOn ||
    (waitingOn === INBOX_WAITING_ON_ME && person === viewer)
  );
}

/** `counts` as a press that reads or dismisses `unread` of the reader's unread threads leaves
 *  them: the unread threads and `needs_you`, which counts them, drop by as many, and never below
 *  zero. The optimistic writes (Mark all read, Dismiss) apply it to the count read; the read their
 *  answer triggers brings the server's own counts. */
export function withUnreadTaken(counts: MeInboxCounts, unread: number): MeInboxCounts {
  const taken = Math.min(unread, counts.threads_unread);
  return {
    ...counts,
    needs_you: Math.max(0, counts.needs_you - taken),
    threads_unread: counts.threads_unread - taken,
  };
}
