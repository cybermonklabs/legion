import {
  anyUnsavedInput,
  saveEverySessionBeforeUnload,
} from "@legion/proof-editor/editing-session";
import type { SaveOutcome } from "@legion/proof-editor/transport";
import { useState } from "react";

/** How long a reload the page starts waits for the stores of its open documents. A store that has
 *  not answered by then holds nothing the page loses: the reload fires the page's `pagehide`,
 *  which keeps in `localStorage` each edit no store has confirmed
 *  (`@legion/proof-editor/unload-fallback`). A browser row's own wait for such a reload stays
 *  under this, so the row can tell a reload that waited for the save from one that only ran this
 *  bound out (e2e/editor-flush.e2e.ts). */
export const SAVE_BOUND_MS = 5_000;

/** What `saving` answered, or `undefined` where `SAVE_BOUND_MS` passed first. */
function answeredWithinBound(saving: Promise<SaveOutcome[]>): Promise<SaveOutcome[] | undefined> {
  const bound = Promise.withResolvers<undefined>();
  const timer = window.setTimeout(() => bound.resolve(undefined), SAVE_BOUND_MS);
  return Promise.race([saving, bound.promise]).finally(() => window.clearTimeout(timer));
}

/** Runs `then` once the input of every open document is a saved row, or the store refused it, or
 *  once `SAVE_BOUND_MS` has passed; with no document open, in the caller's task. */
function afterSave<T>(then: () => T): Promise<T> {
  const saving = saveEverySessionBeforeUnload();
  if (saving === undefined) return Promise.resolve(then());
  return answeredWithinBound(saving).then(then);
}

/**
 * Reloads the page once the input of every open document is a saved row, or the store refused it,
 * or once `SAVE_BOUND_MS` has passed: a reload the page cannot hold back (a chunk that failed to
 * download, a retired build's own reload), in place of `window.location.reload()`. With no
 * document open it reloads in the caller's task, as that call did. Where `stillNeeded` is given
 * and answers false once the save has settled, nothing reloads: a caller whose reload the wait
 * made moot - a reader who began leaving the page in it - says so there.
 */
export function reloadAfterSave(stillNeeded: () => boolean = () => true): Promise<void> {
  return afterSave(() => {
    if (!stillNeeded()) return;
    window.location.reload();
  });
}

/**
 * The reload a person asks for: as `reloadAfterSave`, except that it does not reload while the
 * page shows unsaved input of any document (`anyUnsavedInput`), an open connection's or one a
 * closed connection left, since the reload would end the page and the only place that input shows
 * (`UnsavedInput`); it answers whether it reloaded.
 */
export function reloadUnlessUnsaved(): Promise<boolean> {
  return afterSave(() => {
    if (anyUnsavedInput()) return false;
    window.location.reload();
    return true;
  });
}

/** What a Reload a person pressed says while it holds for unsaved input: that input stays shown
 *  with Copy text (`UnsavedInput`), and the next press reloads. */
export const UNSAVED_HOLD_WORDS =
  "Some edits are not saved in this browser - copy them, then Reload";

/**
 * A Reload button a person presses - the update notice's, the connection pill's and the error
 * boundary's: its first press reloads unless the page shows unsaved input (`reloadUnlessUnsaved`)
 * and holds where it does, and a press while it holds reloads once the save settles
 * (`reloadAfterSave`). `held` says whether it holds, for the words beside the button
 * (`UNSAVED_HOLD_WORDS`).
 */
export function usePersonReload(): { held: boolean; press: () => void } {
  const [held, setHeld] = useState(false);
  return {
    held,
    press: () => {
      if (held) {
        void reloadAfterSave();
        return;
      }
      void reloadUnlessUnsaved().then((reloaded) => {
        if (!reloaded) setHeld(true);
      });
    },
  };
}
