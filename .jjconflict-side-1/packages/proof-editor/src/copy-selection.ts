import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import { readThePage } from "./progressive-build";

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
