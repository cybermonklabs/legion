import type { EditorCreationHold } from "@legion/proof-editor";
import type { CreationHold, CreationState } from "@legion/proof-editor/transport";
import { useSyncExternalStore } from "react";

import type { HoldingState } from "./creation-hold-words";

/** The creation state the status corner's line names, with the document view whose editor
 *  declined an edit under it. One view's line at a time: the latest decline's. */
let shown: { readonly owner: object; readonly state: HoldingState } | undefined;
const listeners = new Set<() => void>();

function show(next: typeof shown): void {
  shown = next;
  for (const listener of listeners) listener();
}

const subscribe = (listener: () => void): (() => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

/** The view `owner`'s connection learned `state`: a line of that view's names it from now on, and
 *  goes once creation is allowed. */
function learned(owner: object, state: CreationState): void {
  if (shown?.owner !== owner) return;
  show(state.state === "allowed" ? undefined : { owner, state });
}

/**
 * The creation hold an editor drawn over a connection whose creation state is `hold` takes, and
 * the line it puts in the status corner: from the editor's first decline, naming what holds
 * creation, through whatever the person types next, until the connection learns creation is
 * allowed or `close` (its editor closed). A changed hold changes the line.
 */
export function creationHoldLine(hold: CreationHold): {
  readonly editor: EditorCreationHold;
  close(): void;
} {
  const owner = {};
  const stop = hold.subscribe((state) => learned(owner, state));
  return {
    close() {
      stop();
      if (shown?.owner === owner) show(undefined);
    },
    editor: {
      hold,
      onDeclined(state) {
        show(state.state === "allowed" ? undefined : { owner, state });
      },
    },
  };
}

/** The creation state the status corner's line names, or undefined while it shows none. */
export function useCreationHoldLine(): HoldingState | undefined {
  return useSyncExternalStore(subscribe, () => shown?.state);
}
