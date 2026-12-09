import type { EditorHandle } from "./editor";

/** What the browser suite installs before a page loads (`e2e/editor.ts`,
 *  `exposeEditorHandles`) to take each document page's mounted editor, by its document's id. It
 *  answers what gives that editor back at the editor's teardown, which gives back that editor
 *  alone: a later mount of the same document may have handed over its own first. */
export type TestEditorHandleCallback = (artifactId: string, handle: EditorHandle) => () => void;

declare global {
  interface Window {
    /** Set only by the browser suite's init script; unset in production. */
    __dispatchOnEditorHandle?: TestEditorHandleCallback;
  }
}

/** Hands `handle`, the mounted editor of document `artifactId`, to the browser suite where it
 *  installed its callback, and answers what gives it back; where it did not, hands nothing over
 *  and answers undefined, so a production page keeps its editor to itself. */
export function registerTestEditorHandle(
  artifactId: string,
  handle: EditorHandle
): (() => void) | undefined {
  return window.__dispatchOnEditorHandle?.(artifactId, handle);
}
