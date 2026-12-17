import { saveEverySessionBeforeUnload } from "@legion/proof-editor/editing-session";

/** How long a reload the page starts waits for the stores of its open documents. A store that has
 *  not answered by then holds nothing the page loses: the reload fires the page's `pagehide`,
 *  which keeps in `localStorage` each edit no store has confirmed
 *  (`@legion/proof-editor/unload-fallback`). */
const SAVE_BOUND_MS = 5_000;

/**
 * Reloads the page once the input of every open document is a saved row, or the store refused it,
 * which the page then shows as not saved, with its text to copy, or once `SAVE_BOUND_MS` has
 * passed: what a reload the page starts does, in place of `window.location.reload()`. With no
 * document open it reloads in the caller's task, as that call did. A reload the browser starts
 * cannot wait, and the page's `pagehide` keeps that input.
 */
export function reloadAfterSave(): Promise<void> {
  const saving = saveEverySessionBeforeUnload();
  if (saving === undefined) {
    window.location.reload();
    return Promise.resolve();
  }
  const bound = Promise.withResolvers<void>();
  const timer = window.setTimeout(bound.resolve, SAVE_BOUND_MS);
  return Promise.race([saving, bound.promise]).then(() => {
    window.clearTimeout(timer);
    window.location.reload();
  });
}
