import { useSyncExternalStore } from "react";

import type { EditDeclined } from "./editor";

/** What the status corner says: an edit the document editor declined, or `unsent`, the edits a
 *  connection's backstop kept from the server because they would delete a block holding content
 *  this page may not create (`onBackstopTripped`). */
export type DeclinedNotice = EditDeclined | { readonly kind: "unsent" };

/** The notice the status corner shows, with the document view whose editor or connection gave it. */
let shown: { readonly owner: object; readonly edit: DeclinedNotice } | undefined;
const listeners = new Set<() => void>();

function show(next: typeof shown): void {
  shown = next;
  for (const listener of listeners) listener();
}

const subscribe = (listener: () => void): (() => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

/** Shows `edit`, which the editor of the document view `owner` declined, or which that view's
 *  connection did not send, in place of whatever was shown before: the corner says one reason at
 *  a time. */
export function noteDeclinedEdit(owner: object, edit: DeclinedNotice): void {
  show({
    owner,
    edit: edit.kind === "unsent" ? { kind: "unsent" } : { kind: edit.kind, node: edit.node },
  });
}

/** Lets go of the notice shown while it is `owner`'s: the person's next edit in that view, or
 *  that view's editor torn down. Another view's edit, an Undo or Redo that applied, another
 *  reader's change, a caret move and a blur leave it shown, since the editor reports none of
 *  them. */
export function clearDeclinedEdit(owner: object): void {
  if (shown?.owner === owner) show(undefined);
}

/** The notice the status corner shows, or undefined while there is none. */
export function useDeclinedEdit(): DeclinedNotice | undefined {
  return useSyncExternalStore(subscribe, () => shown?.edit);
}
