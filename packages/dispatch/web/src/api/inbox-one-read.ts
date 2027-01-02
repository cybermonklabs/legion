import type { InboxRow, MyRepliesResponse, MyReplyRow } from "@legion/contracts";
import type { MeInbox, MeInboxCounts, MeInboxEntry } from "@legion/contracts/dispatch-api-v2";
import type { MyInboxRead } from "./client";

export const UNASSIGNED_FILTER_VALUE = "unassigned";
export const EVERYONE_FILTER_VALUE = "everyone";

export const INBOX_WAITING_ON_ME = "me";

export const INBOX_WAITING_ON_ANYONE = "anyone";

interface Labeled {
  readonly labels?: readonly string[];
}

function labeled<Row>(item: object, entry: MeInboxEntry): Row {
  const labels: readonly string[] | undefined = entry.labels;
  return (Array.isArray(labels) ? { ...item, labels } : item) as Row;
}

export function rowLabelsOf(row: object): readonly string[] | undefined {
  const { labels } = row as Labeled;
  return Array.isArray(labels) ? labels : undefined;
}

export function inboxAsksOf(answer: MeInbox): InboxRow[] {
  const asks: InboxRow[] = [];
  for (const entry of answer.items ?? []) {
    if (entry.kind === "ask" && entry.ask != null) asks.push(labeled(entry.ask, entry));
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
      rows.push(labeled(entry.thread, entry));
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
