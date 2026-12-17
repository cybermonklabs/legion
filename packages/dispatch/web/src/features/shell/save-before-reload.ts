import {
  anyUnsavedInput,
  saveEverySessionBeforeUnload,
} from "@legion/proof-editor/editing-session";
import type { SaveOutcome } from "@legion/proof-editor/transport";

/** How long a reload the page starts waits for the stores of its open documents. A store that has
 *  not answered by then holds nothing the page loses: the reload fires the page's `pagehide`,
 *  which keeps in `localStorage` each edit no store has confirmed
 *  (`@legion/proof-editor/unload-fallback`). */
const SAVE_BOUND_MS = 5_000;

/** What `saving` answered, or `undefined` where `SAVE_BOUND_MS` passed first. */
function answeredWithinBound(saving: Promise<SaveOutcome[]>): Promise<SaveOutcome[] | undefined> {
  const bound = Promise.withResolvers<undefined>();
  const timer = window.setTimeout(() => bound.resolve(undefined), SAVE_BOUND_MS);
  return Promise.race([saving, bound.promise]).finally(() => window.clearTimeout(timer));
}

/**
 * Reloads the page once the input of every open document is a saved row, or the store refused it,
 * or once `SAVE_BOUND_MS` has passed: a reload the page cannot hold back (a chunk that failed to
 * download, a retired build's own reload), in place of `window.location.reload()`. With no
 * document open it reloads in the caller's task, as that call did.
 */
export function reloadAfterSave(): Promise<void> {
  const saving = saveEverySessionBeforeUnload();
  if (saving === undefined) {
    window.location.reload();
    return Promise.resolve();
  }
  return answeredWithinBound(saving).then(() => window.location.reload());
}

/**
 * The reload a person asks for: as `reloadAfterSave`, except that it does not reload while the
 * page shows unsaved input of any document (`anyUnsavedInput`), an open connection's or one a
 * closed connection left, since the reload would end the page and the only place that input shows
 * (`UnsavedInput`); it answers whether it reloaded.
 */
export function reloadUnlessUnsaved(): Promise<boolean> {
  const reloadUnlessShown = (): boolean => {
    if (anyUnsavedInput()) return false;
    window.location.reload();
    return true;
  };
  const saving = saveEverySessionBeforeUnload();
  if (saving === undefined) return Promise.resolve(reloadUnlessShown());
  return answeredWithinBound(saving).then(reloadUnlessShown);
}
