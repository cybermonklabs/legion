import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import { readThePage } from "./progressive-build";

/** Has a read-only view read the page's selection before ProseMirror serializes a copy of it. The
 * browser reports a selection change a task later, and a read-only view runs no keydown flush, so
 * a copy right after the reader selected would serialize the selection from before. The listener
 * runs in the capture phase, before ProseMirror's own copy handler, and leaves the event and its
 * serialization to that handler. */
export const copySelectionPlugin = $prose(
  () =>
    new Plugin({
      view: (view) => {
        const readBeforeCopy = (): void => {
          if (!view.editable && !view.isDestroyed) readThePage(view);
        };
        view.dom.addEventListener("copy", readBeforeCopy, { capture: true });
        return {
          destroy: () => view.dom.removeEventListener("copy", readBeforeCopy, { capture: true }),
        };
      },
    })
);
