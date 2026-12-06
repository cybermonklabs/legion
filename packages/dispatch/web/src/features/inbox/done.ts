/**
 * What Done lists (the panels design, dispatch://INFRA-6758/artifact/panels-design-md, 6.3 and
 * 6.7): the union of two reads, each thread once, newest handled first.
 *
 * 1. Every thread the reader dismissed: the Dismissed read (`GET /api/v1/me/replies?state=
 *    dismissed`, pages of 200 by cursor), an ask's reply thread, a comment's, a message's and an
 *    Agent row's.
 * 2. Every ask the reader answered or replied to: the answers read (`GET /api/v1/me/answers`,
 *    pages of 50), approvals included, whatever the ask's state and wherever its thread is.
 *
 * An ask's thread id is the ask's own id, so an ask in both sets is one row: its dismissed
 * thread's, carrying the ask's record. An ask in the second set alone is an `AnsweredAsk` row.
 *
 * One row for each thread or ask is question 2 of the design's section 14 (one row per item, or
 * one row per act): `doneList` below is the one place that sets it, by grouping the answers read
 * by its ask before it makes a row.
 */

import type { MyAnswerRow, MyReplyRow } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { DONE_WORDS } from "./done-words";
import type { AnsweredAsk, InboxListRow } from "./list-row";
import { rowId } from "./list-row";

/** The words an approval's answer picks for a request of changes (`useAskAnswerForm`). */
export const REQUEST_CHANGES = "Request changes";

/** Whether an approval's answer requests changes rather than approving. */
export function requestsChanges(entry: MyAnswerRow): boolean {
  return (entry.answer?.selected ?? []).includes(REQUEST_CHANGES);
}

/** When a thread was dismissed, as Done orders it: its dismissal, else its newest reply. */
function dismissedAt(thread: MyReplyRow): string {
  return thread.dismissed_at ?? thread.reply.created_at;
}

/** One ask's record: the reader's answers and replies on it, newest first. Never empty. */
export type DoneRecord = readonly [MyAnswerRow, ...MyAnswerRow[]];

/** How a row of Done got there: the reader's newest act on it, its time and its word (the
 *  design's 6.3), and whether the Inbox lists it too ("In Inbox"). */
export interface Handled {
  readonly at: string;
  readonly inInbox: boolean;
  readonly word: string;
}

/** Which read **Show more** reads next: the one behind, whose oldest loaded row is the newer. */
export type DoneRead = "answers" | "dismissed";

export interface DoneList {
  /** How each row got here, by its row id. */
  readonly handled: ReadonlyMap<string, Handled>;
  /** Each ask's record, by the ask's id. */
  readonly records: ReadonlyMap<string, DoneRecord>;
  /** The rows Done draws, newest handled first. */
  readonly rows: readonly InboxListRow[];
  /** The read **Show more** reads next, or undefined while neither has another page. */
  readonly behind: DoneRead | undefined;
}

/** The handled word of one answer or reply among its ask's entries (newest first): a reply was
 *  Replied; an approval's answer Approved, or Changes requested; an answer with an earlier answer
 *  of the reader's under it Answer changed; any other Answered. */
export function entryHandled(entry: MyAnswerRow, entries: readonly MyAnswerRow[]): string {
  const words = DONE_WORDS.handled;
  if (entry.kind === "reply") return words.replied;
  if (entry.ask_kind === "approval") {
    return requestsChanges(entry) ? words.changes : words.approved;
  }
  for (let at = entries.indexOf(entry) + 1; at < entries.length; at += 1) {
    if (entries[at].kind === "answer") return words.changed;
  }
  return words.answered;
}

/** What an answer of the record is now (the design's 6.5): `current` while the ask is answered
 *  with it, `replaced` where a later answer of the reader's replaced it, and `stale` otherwise -
 *  the ask is open again or closed, or somebody else answered after the reader. A reply has
 *  none. */
export function entryState(
  entry: MyAnswerRow,
  entries: readonly MyAnswerRow[]
): "current" | "replaced" | "stale" | undefined {
  if (entry.kind !== "answer") return undefined;
  if (entry.current) return "current";
  const end = entries.indexOf(entry);
  for (let at = 0; at < end; at += 1) {
    if (entries[at].kind === "answer") return "replaced";
  }
  return "stale";
}

/** The newer of two times, as the reads write them. */
function newer(left: string, right: string): string {
  return compareTimestamps(left, right) >= 0 ? left : right;
}

/**
 * Done's rows out of what each read has loaded so far (`answers` newest first, as the read
 * answers them; `dismissed` newest dismissal first), with `more` saying which read has another
 * page. `listedOf` names the Inbox's own row for an ask while the Inbox lists the ask or its
 * thread, which makes its row "In Inbox".
 *
 * A row is drawn only when it is newer than the oldest row each read with another page has
 * loaded (6.7), so a later page never puts a row above one already drawn; **Show more** reads the
 * next page of the read that set that bound (`behind`).
 */
export function doneList({
  answers,
  dismissed,
  listedOf,
  more,
}: {
  answers: readonly MyAnswerRow[];
  dismissed: readonly MyReplyRow[];
  listedOf: (askId: string) => InboxListRow | undefined;
  more: { readonly answers: boolean; readonly dismissed: boolean };
}): DoneList {
  // One record per ask, its entries in the read's own order, newest first: the one place that
  // makes Done one row per item rather than one per act (question 2).
  const records = new Map<string, [MyAnswerRow, ...MyAnswerRow[]]>();
  for (const entry of answers) {
    const entries = records.get(entry.ask_id);
    if (entries === undefined) records.set(entry.ask_id, [entry]);
    else entries.push(entry);
  }
  const handled = new Map<string, Handled>();
  const rows: InboxListRow[] = [];
  const dismissedAsks = new Set<string>();
  for (const thread of dismissed) {
    const row: InboxListRow = { kind: "thread", thread };
    const record = thread.kind === "ask" ? records.get(thread.thread_id) : undefined;
    if (thread.kind === "ask") dismissedAsks.add(thread.thread_id);
    const threadDismissedAt = dismissedAt(thread);
    const newest = record?.[0];
    const answeredLater = newest !== undefined && newer(newest.at, threadDismissedAt) === newest.at;
    handled.set(rowId(row), {
      at: newest === undefined ? threadDismissedAt : newer(newest.at, threadDismissedAt),
      inInbox: thread.kind === "ask" && listedOf(thread.thread_id)?.kind === "ask",
      word:
        answeredLater && record !== undefined
          ? entryHandled(newest, record)
          : DONE_WORDS.handled.dismissed,
    });
    rows.push(row);
  }
  for (const [askId, entries] of records) {
    if (dismissedAsks.has(askId)) continue;
    const listed = listedOf(askId);
    const answered: AnsweredAsk = { entries, id: askId, listed };
    const row: InboxListRow = { answered, kind: "answered" };
    handled.set(askId, {
      at: entries[0].at,
      inInbox: listed !== undefined,
      word: entryHandled(entries[0], entries),
    });
    rows.push(row);
  }
  // The bound of 6.7: the newer of the oldest rows the reads with another page have loaded.
  const oldestDismissed = dismissed.at(-1);
  const oldestAnswer = answers.at(-1);
  const bounds: { at: string; read: DoneRead }[] = [];
  if (more.dismissed && oldestDismissed !== undefined) {
    bounds.push({ at: dismissedAt(oldestDismissed), read: "dismissed" });
  }
  if (more.answers && oldestAnswer !== undefined) {
    bounds.push({ at: oldestAnswer.at, read: "answers" });
  }
  const bound = bounds.reduce<{ at: string; read: DoneRead } | undefined>(
    (kept, next) => (kept === undefined || newer(next.at, kept.at) === next.at ? next : kept),
    undefined
  );
  // A tie keeps the order the rows were pushed in (the sort is stable): each read's own, which
  // for the dismissed threads breaks a tie by the thread's id, highest first, as the Dismissed
  // view drew them (6.7: "as both of today's places order"). Each row's time is read once,
  // before the sort.
  const drawn = rows
    .map((row) => ({ at: handled.get(rowId(row))?.at ?? "", row }))
    .filter(({ at }) => bound === undefined || compareTimestamps(at, bound.at) >= 0)
    .sort((left, right) => compareTimestamps(right.at, left.at))
    .map(({ row }) => row);
  return {
    behind: bound?.read ?? (more.dismissed ? "dismissed" : more.answers ? "answers" : undefined),
    handled,
    records,
    rows: drawn,
  };
}
