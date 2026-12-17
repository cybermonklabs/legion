import { saveEverySessionBeforeUnload } from "@legion/proof-editor/editing-session";

/**
 * Reloads the page once the input of every open document is a saved row, or the store refused it,
 * which the page then shows as not saved, with its text to copy: what a reload the page starts
 * does, in place of `window.location.reload()`. A reload the browser starts cannot wait, and the
 * page's `pagehide` keeps that input (`@legion/proof-editor/unload-fallback`).
 */
export async function reloadAfterSave(): Promise<void> {
  await saveEverySessionBeforeUnload();
  window.location.reload();
}
