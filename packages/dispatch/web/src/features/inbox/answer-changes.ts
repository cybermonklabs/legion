import { useSyncExternalStore } from "react";

import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { type InboxListRow, rowId } from "./list-row";

const changing = new Map<string, Set<symbol>>();
const listeners = new Set<() => void>();
let version = 0;

export function markAnswerChange(askId: string, form: symbol, underWay: boolean): void {
  const forms = changing.get(askId);
  if ((forms?.has(form) ?? false) === underWay) return;
  if (underWay) {
    if (forms === undefined) changing.set(askId, new Set([form]));
    else forms.add(form);
  } else if (forms !== undefined) {
    forms.delete(form);
    if (forms.size === 0) changing.delete(askId);
  }
  version += 1;
  for (const listener of [...listeners]) listener();
}

export function answerChangeUnderWay(askId: string): boolean {
  return changing.has(askId);
}

/** The ask whose recorded answer a change on `row` changes: an answered row's ask in Done, an
 *  ask's own row, or an ask's thread row in the Inbox. Undefined for a row no change is made on. */
export function changedAskOf(row: InboxListRow): string | undefined {
  if (row.kind === "answered") return row.answered.id;
  if (row.kind === "ask") return row.ask.id;
  return row.thread.kind === "ask" ? row.thread.thread_id : undefined;
}

/**
 * The row among `rows` that `ask`'s change is made on, other than `from`: where a read lists that
 * ask under another row id, the row it moved to, which stands at the place of `from`. Done lists
 * an answered ask under its thread's id while the reader has that thread dismissed, and their own
 * change of the answer dismisses it again. None for no ask.
 */
export function askMovedTo(
  rows: Iterable<InboxListRow>,
  ask: string | undefined,
  from: string
): string | undefined {
  if (ask === undefined) return undefined;
  for (const row of rows) {
    if (rowId(row) !== from && changedAskOf(row) === ask) return rowId(row);
  }
  return undefined;
}

/**
 * The press of the reader's own act that last ended a change of each ask's answer: their
 * Cancel, their Save that landed, a refusal of that Save that closes the change, or a kept
 * Retry of it that landed or was refused so. Each act's own press - Cancel's, or the press the
 * write began under, never whatever press is armed when Dispatch answers - and it counts only
 * while that press is live. The Inbox reads it only against its column's keep of the item
 * (`changeEndAfterKeep` in `keep-start.ts`): for whether the reader took an item (`readerTook` in
 * `Inbox.tsx`) and for the landing on the ask's Change answer (`useInboxHandOff`).
 */
const endedBy = new Map<string, WritePress>();

/** Records `press` as the press of the reader's own act that ended a change of `askId`'s answer.
 *  With no press it records nothing. */
export function recordChangeEnd(askId: string, press: WritePress): void {
  if (press !== null) endedBy.set(askId, press);
}

/** The press of the reader's own act that ended a change of `askId`'s answer while that press
 *  is still live, else null. */
export function changeEndPress(askId: string): WritePress {
  const press = endedBy.get(askId);
  if (press === undefined) return null;
  if (press === pressOfWrite()) return press;
  endedBy.delete(askId);
  return null;
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useAnswerChanges(): number {
  return useSyncExternalStore(
    subscribe,
    () => version,
    () => version
  );
}
