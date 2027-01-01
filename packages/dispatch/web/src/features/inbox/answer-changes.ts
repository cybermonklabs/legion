import { useSyncExternalStore } from "react";

import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { inboxRowOf, rowId } from "./list-row";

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

export function changedAskOf(row: { readonly kind: string }): string | undefined {
  const inbox = inboxRowOf(row);
  if (inbox === undefined) return undefined;
  if (inbox.kind === "answered") return inbox.answered.id;
  if (inbox.kind === "ask") return inbox.ask.id;
  return inbox.thread.kind === "ask" ? inbox.thread.thread_id : undefined;
}

export function askMovedTo(
  rows: Iterable<{ readonly kind: string }>,
  ask: string | undefined,
  from: string
): string | undefined {
  if (ask === undefined) return undefined;
  for (const row of rows) {
    const inbox = inboxRowOf(row);
    if (inbox !== undefined && rowId(inbox) !== from && changedAskOf(inbox) === ask) {
      return rowId(inbox);
    }
  }
  return undefined;
}

const endedBy = new Map<string, WritePress>();

export function recordChangeEnd(askId: string, press: WritePress): void {
  if (press !== null) endedBy.set(askId, press);
}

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
