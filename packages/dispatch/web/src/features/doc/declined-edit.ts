import { useSyncExternalStore } from "react";

import type { EditDeclined } from "./editor";

/** The decline the status corner shows, with the document view whose editor reported it. */
let shown: { readonly owner: object; readonly edit: EditDeclined } | undefined;
const listeners = new Set<() => void>();

function show(next: typeof shown): void {
  shown = next;
  for (const listener of listeners) listener();
}

const subscribe = (listener: () => void): (() => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

/** Shows `edit`, which the editor of the document view `owner` declined, in place of whatever
 *  decline was shown before: the corner says one reason at a time. */
export function noteDeclinedEdit(owner: object, edit: EditDeclined): void {
  show({ owner, edit: { kind: edit.kind, node: edit.node } });
}

/** Lets go of the decline shown while it is `owner`'s: the person's next edit in that view, or
 *  that view's editor torn down. Another view's edit, an undo, another reader's change, a caret
 *  move and a blur leave it shown, since the editor reports none of them. */
export function clearDeclinedEdit(owner: object): void {
  if (shown?.owner === owner) show(undefined);
}

/** The decline the status corner shows, or undefined while there is none. */
export function useDeclinedEdit(): EditDeclined | undefined {
  return useSyncExternalStore(subscribe, () => shown?.edit);
}
