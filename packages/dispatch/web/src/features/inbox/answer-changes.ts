import { useSyncExternalStore } from "react";

/**
 * The asks whose recorded answer a form is changing with words other than that answer's: writing
 * under way, for which the Inbox keeps the ask's row on screen after it leaves the list
 * (`changeUnderWay` in `pane-selection.ts`). The words stay the form's own and no draft
 * (`changeAnswerWords` in `useAskAnswerForm.ts`): this holds only that a change is under way, by
 * ask and by the form making it.
 */
const changing = new Map<string, Set<symbol>>();
const listeners = new Set<() => void>();
let version = 0;

/** Records whether `form`'s change of `askId`'s recorded answer is under way. */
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

/** Whether a form is changing `askId`'s recorded answer with words other than that answer's. */
export function answerChangeUnderWay(askId: string): boolean {
  return changing.has(askId);
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Draws the caller again whenever a change starts or stops being under way, so a row kept for
 *  one is let go the moment it is sent or cancelled. */
export function useAnswerChanges(): number {
  return useSyncExternalStore(
    subscribe,
    () => version,
    () => version
  );
}
