import { useSyncExternalStore } from "react";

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
