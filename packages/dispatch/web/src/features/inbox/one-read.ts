import type { MeInbox, MeInboxCounts, MeInboxPriorityRank } from "@legion/contracts/dispatch-api-v2";

import type { MyInboxRead } from "../../api/client";
import type { InboxRow, MyRepliesResponse, MyReplyRow } from "../../api/types";
import { EVERYONE_FILTER_VALUE, UNASSIGNED_FILTER_VALUE } from "./sections";

export const INBOX_WAITING_ON_ME = "me";

export const INBOX_WAITING_ON_ANYONE = "anyone";

function withRank<T>(row: T, priority_rank: MeInboxPriorityRank | null | undefined) {
  return priority_rank ? { ...row, priority_rank } : row;
}

export function inboxAsksOf(answer: MeInbox): InboxRow[] {
  const asks: InboxRow[] = [];
  for (const entry of answer.items ?? []) {
    if (entry.kind !== "ask" || entry.ask == null) continue;
    const ask = entry.ask as unknown as InboxRow;
    asks.push(withRank(ask, entry.priority_rank));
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
      const thread = entry.thread as unknown as MyReplyRow;
      rows.push(withRank(thread, entry.priority_rank));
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

export function withUnreadTaken(counts: MeInboxCounts, unread: number): MeInboxCounts {
  const taken = Math.min(unread, counts.threads_unread);
  return {
    ...counts,
    needs_you: Math.max(0, counts.needs_you - taken),
    threads_unread: counts.threads_unread - taken,
  };
}
