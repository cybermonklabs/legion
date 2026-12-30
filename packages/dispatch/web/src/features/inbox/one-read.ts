import type { MeInbox, MeInboxCounts } from "@legion/contracts/dispatch-api-v2";

import type { MyInboxRead } from "../../api/client";
import type { InboxRow, MyRepliesResponse, MyReplyRow } from "../../api/types";
import { EVERYONE_FILTER_VALUE, UNASSIGNED_FILTER_VALUE } from "./sections";

export const INBOX_WAITING_ON_ME = "me";

export const INBOX_WAITING_ON_ANYONE = "anyone";

export function inboxAsksOf(answer: MeInbox): InboxRow[] {
  const asks: InboxRow[] = [];
  for (const entry of answer.items ?? []) {
    if (entry.kind === "ask" && entry.ask != null) asks.push(entry.ask as unknown as InboxRow);
  }
  return asks;
}

export function withoutAsks(read: MyInboxRead): MyInboxRead {
  const items = (read.answer.items ?? []).filter((entry) => entry.kind !== "ask");
  return { ...read, answer: { ...read.answer, items, total: items.length } };
}

export function inboxThreadsOf({ answer, asOf }: MyInboxRead): MyRepliesResponse {
  const rows: MyReplyRow[] = [];
  for (const entry of answer.items ?? []) {
    if (entry.kind === "thread" && entry.thread != null) {
      rows.push(entry.thread as unknown as MyReplyRow);
    }
  }
  return {
    as_of: asOf,
    limit: rows.length,
    ...(answer.mute_held === undefined ? {} : { mute_held: answer.mute_held }),
    offset: 0,
    rows,
    total: rows.length,
  };
}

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

export function readsOnePerson(waitingOn: string): boolean {
  return waitingOn !== INBOX_WAITING_ON_ME && waitingOn !== INBOX_WAITING_ON_ANYONE;
}

export function listHoldsAsksOf(waitingOn: string, person: string, viewer: string): boolean {
  return (
    waitingOn === INBOX_WAITING_ON_ANYONE ||
    person === waitingOn ||
    (waitingOn === INBOX_WAITING_ON_ME && person === viewer)
  );
}

export interface UnreadTaken {
  readonly needs_you: number;
  readonly threads_unread: number;
}

export function unreadTaken(counts: MeInboxCounts, unread: number): UnreadTaken {
  const threads = Math.min(unread, counts.threads_unread);
  return { needs_you: Math.min(threads, counts.needs_you), threads_unread: threads };
}

export function withUnreadTaken(counts: MeInboxCounts, unread: number): MeInboxCounts {
  return withUnreadMoved(counts, unreadTaken(counts, unread), -1);
}

export function withUnreadGiven(counts: MeInboxCounts, taken: UnreadTaken): MeInboxCounts {
  return withUnreadMoved(counts, taken, 1);
}

function withUnreadMoved(counts: MeInboxCounts, moved: UnreadTaken, sign: 1 | -1): MeInboxCounts {
  return {
    ...counts,
    needs_you: counts.needs_you + sign * moved.needs_you,
    threads_unread: counts.threads_unread + sign * moved.threads_unread,
  };
}
