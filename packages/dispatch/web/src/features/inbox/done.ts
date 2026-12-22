/**
 * What Done lists, the Inbox's one view of what the reader handled (dispatch://INFRA-8121/spec,
 * R1): the union of two reads, each thread once, newest handled first.
 *
 * 1. Every thread the reader dismissed: the Dismissed read (`GET /api/v1/me/replies?state=
 *    dismissed`, pages of 200 by cursor), an ask's reply thread, a comment's, a message's and an
 *    Agent row's.
 * 2. Every ask the reader answered or replied to: the answers read (`GET /api/v1/me/answers`,
 *    pages of 50), approvals included, whatever the ask's state and wherever its thread is.
 *
 * An ask's thread id is the ask's own id, so an ask in both sets is one row: the answered ask,
 * carrying its dismissed thread (`AnsweredAsk.thread`). An ask in the second set alone is an
 * answered ask with no thread, and a thread that is no answered ask's is a thread row.
 */
import type { MyAnswerRow, MyReplyRow } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { InboxAnsweredBy } from "../refs/routes";
import { DONE_WORDS } from "./done-words";
import { type AnsweredAsk, type InboxListRow, rowId, rowLastActivityAt } from "./list-row";

/** The words an approval's answer picks for a request of changes (`useAskAnswerForm`). */
export const REQUEST_CHANGES = "Request changes";

/** The scope a personal token holds to answer for its person (`model.ScopeApprove`). */
const APPROVE_SCOPE = "approve";

/** Equal handled times follow the Dismissed read's cursor order: entity id descending, by
 *  bytes, not locale. Use the ask/thread id rather than a rendering prefix so joining an
 *  answered ask to its dismissed thread never changes its key. */
function orderId(row: InboxListRow): string {
  if (row.kind === "thread") return row.thread.thread_id;
  return row.kind === "answered" ? row.answered.id : row.ask.id;
}

/** Which read **Show more** reads next: the one behind, whose oldest loaded row is the newer. */
export type DoneRead = "answers" | "dismissed";

/** Done's rows, and the read its **Show more** reads next, or undefined where neither read has
 *  another page. */
export interface DoneRows {
  readonly behind: DoneRead | undefined;
  readonly rows: readonly InboxListRow[];
}

/** The reader's newest answer among an ask's entries (newest first), or undefined where they
 *  only replied on it. */
export function newestAnswer(entries: readonly MyAnswerRow[]): MyAnswerRow | undefined {
  return entries.find((entry) => entry.kind === "answer");
}

/** Whether an answer was made through a personal token of the reader's that holds `approve`
 *  (`through_token`, from the act's record), and not by the reader at a browser: the answers
 *  Done marks with the agent that made them, and the ones **Answered by: an agent** keeps. A
 *  token without `approve` answers as the reader does, and is not marked. */
export function answeredThroughApproveToken(entry: MyAnswerRow | undefined): boolean {
  return entry?.through_token?.scopes?.includes(APPROVE_SCOPE) === true;
}

/** Who Done says made an answered ask's newest answer, as **Answered by** names its choices:
 *  `agent` for an approve token's, `you` for every other, and undefined for an ask the reader
 *  only replied on, which no choice keeps. */
export function answeredBy(answered: AnsweredAsk): InboxAnsweredBy | undefined {
  const answer = newestAnswer(answered.entries);
  if (answer === undefined) return undefined;
  return answeredThroughApproveToken(answer) ? "agent" : "you";
}

/** Whether a row survives **Answered by**: nothing chosen keeps every row, and a choice keeps the
 *  answered asks whose newest answer it names, and no dismissed thread, which no answer made. */
export function inAnsweredByFilter(
  row: InboxListRow,
  chosen: readonly InboxAnsweredBy[] | undefined
): boolean {
  if (chosen === undefined || chosen.length === 0) return true;
  if (row.kind !== "answered") return false;
  const by = answeredBy(row.answered);
  return by !== undefined && chosen.includes(by);
}

/** The word a row of an answered ask says it was handled with, after its newest act: a reply was
 *  Replied; an approval's answer Approved, or Changes requested; an answer with an earlier answer
 *  of the reader's under it Answer changed; any other Answered. A thread the reader dismissed
 *  after their last answer or reply was Dismissed. */
export function handledWord(answered: AnsweredAsk): string {
  const words = DONE_WORDS.handled;
  const [newest] = answered.entries;
  const dismissedAt = answered.thread?.dismissed_at;
  if (
    dismissedAt !== undefined &&
    dismissedAt !== null &&
    compareTimestamps(dismissedAt, newest.at) > 0
  ) {
    return words.dismissed;
  }
  if (newest.kind === "reply") return words.replied;
  if (newest.ask_kind === "approval") {
    return (newest.answer?.selected ?? []).includes(REQUEST_CHANGES)
      ? words.changes
      : words.approved;
  }
  // An answer later than the place the row kept when the reader pressed Change answer is the
  // change they saved, even where the answer before it has moved onto a page not loaded yet.
  const changedHere =
    answered.keptAt !== undefined && compareTimestamps(newest.at, answered.keptAt) > 0;
  return changedHere || answered.entries.slice(1).some((earlier) => earlier.kind === "answer")
    ? words.changed
    : words.answered;
}

/** What the server says of a current answer it will not change, or undefined where it changes
 *  it (`POST /api/v1/asks/{id}/answer`): an approval's answer never changes, a closed ask takes
 *  none, and an ask open again takes a new answer rather than a change. An answer that is no
 *  longer the ask's own, though the ask is answered, was replaced since: "Changed since". These
 *  are the Answered by you page's words, kept in Change answer's place. */
export function unchangeableReason(entry: MyAnswerRow): string | undefined {
  const words = DONE_WORDS.unchangeable;
  if (entry.ask_kind === "approval") return words.approval;
  if (entry.ask_state === "resolved") return words.closed;
  if (entry.ask_state !== "answered") return words.reopened;
  if (!entry.current) return words.changed;
  return undefined;
}

/** The newer of two times, as the reads write them. */
function newer(left: string, right: string): string {
  return compareTimestamps(left, right) >= 0 ? left : right;
}

/**
 * Done's rows out of what each read has loaded so far (`answers` newest first, as the read
 * answers; `dismissed` newest dismissal first), and whether each has another page (`more`).
 *
 * One row per ask: the answers read is grouped by its ask before a row is made, and an ask whose
 * thread is among the dismissed is that one row, carrying the thread. Each row is placed by the
 * reader's newest act on it - an answer, a reply, or the dismissal - save a row whose answer the
 * reader changed from this view (`keptAt`), which keeps the place it had when they changed it, so
 * the list keeps its place after a save.
 *
 * A row is drawn only when it is newer than the oldest row each read with another page has
 * loaded, so a later page never puts a row above one already drawn; **Show more** reads the next
 * page of the read that set that bound (`behind`).
 */
export function doneRows({
  answers,
  dismissed,
  keptAt,
  more,
}: {
  answers: readonly MyAnswerRow[];
  dismissed: readonly MyReplyRow[];
  keptAt: ReadonlyMap<string, string>;
  more: { readonly answers: boolean; readonly dismissed: boolean };
}): DoneRows {
  const grouped = new Map<string, MyAnswerRow[]>();
  for (const entry of answers) {
    const entries = grouped.get(entry.ask_id);
    if (entries === undefined) grouped.set(entry.ask_id, [entry]);
    else entries.push(entry);
  }
  const threadOfAsk = new Map<string, MyReplyRow>();
  const rows: InboxListRow[] = [];
  for (const thread of dismissed) {
    if (thread.kind === "ask" && grouped.has(thread.thread_id)) {
      threadOfAsk.set(thread.thread_id, thread);
    } else {
      rows.push({ kind: "thread", thread });
    }
  }
  for (const [id, [newest, ...rest]] of grouped) {
    if (newest === undefined) continue;
    const thread = threadOfAsk.get(id);
    const dismissedAt = thread?.dismissed_at;
    rows.push({
      answered: {
        entries: [newest, ...rest],
        handledAt:
          dismissedAt === undefined || dismissedAt === null
            ? newest.at
            : newer(newest.at, dismissedAt),
        id,
        keptAt: keptAt.get(id),
        thread,
      },
      kind: "answered",
    });
  }
  // A dismissed thread is placed by its dismissal, the act that brought it here, and every other
  // row by the reader's newest act on it (`handledAt`).
  const actedAt = (row: InboxListRow): string =>
    row.kind === "thread"
      ? (row.thread.dismissed_at ?? row.thread.reply.created_at)
      : rowLastActivityAt(row);
  // Where a row stands in the list: where it was acted on, but for a row whose answer the reader
  // changed from Done, which keeps the place it had before the change.
  const placedAt = (row: InboxListRow): string =>
    (row.kind === "answered" ? row.answered.keptAt : undefined) ?? actedAt(row);
  // The bound: the newer of the oldest rows the reads with another page have loaded.
  const bounds: { at: string; read: DoneRead }[] = [];
  const oldestDismissed = dismissed.at(-1);
  if (more.dismissed && oldestDismissed !== undefined) {
    bounds.push({
      at: oldestDismissed.dismissed_at ?? oldestDismissed.reply.created_at,
      read: "dismissed",
    });
  }
  const oldestAnswer = answers.at(-1);
  if (more.answers && oldestAnswer !== undefined) {
    bounds.push({ at: oldestAnswer.at, read: "answers" });
  }
  const bound = bounds.reduce<{ at: string; read: DoneRead } | undefined>(
    (kept, next) => (kept === undefined || newer(next.at, kept.at) === next.at ? next : kept),
    undefined
  );
  // Whether a row is drawn is read off when it was acted on, never off a kept place: a change of
  // the oldest answer a page loaded moves that page's own bound, and a kept place below the
  // bound would take the changed row off the list.
  const drawn = rows
    .filter((row) => bound === undefined || compareTimestamps(actedAt(row), bound.at) >= 0)
    .sort((left, right) => {
      const byTime = compareTimestamps(placedAt(right), placedAt(left));
      if (byTime !== 0) return byTime;
      const leftId = orderId(left);
      const rightId = orderId(right);
      if (leftId !== rightId) return leftId < rightId ? 1 : -1;
      const leftRow = rowId(left);
      const rightRow = rowId(right);
      return leftRow < rightRow ? 1 : leftRow > rightRow ? -1 : 0;
    });
  return {
    behind: bound?.read ?? (more.dismissed ? "dismissed" : more.answers ? "answers" : undefined),
    rows: drawn,
  };
}
