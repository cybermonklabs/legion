import { innermostModal, watchModals } from "@legion/design/ui";
import { useSyncExternalStore } from "react";

import { selectionBarKeys } from "../threads/quote-reply";
import { DIALOG_SCOPE, type KeyBinding, useKeymap, useKeymapScope } from "./keymap";
import { dialogOpenWithin } from "./useDialog";

function insideTheModal(modal: HTMLElement): boolean {
  const selection = window.getSelection();
  if (selection === null || selection.rangeCount === 0) return false;
  return modal.contains(selection.getRangeAt(0).commonAncestorContainer);
}

export function usePackageDialogKeys(): void {
  const open = useSyncExternalStore(watchModals, innermostModal, (): HTMLElement | null => null);
  const modal = open !== null && dialogOpenWithin([open]) ? null : open;
  useKeymapScope(modal === null ? null : DIALOG_SCOPE);
  useKeymap(
    DIALOG_SCOPE,
    modal === null
      ? []
      : selectionBarKeys().map(
          (binding): KeyBinding => ({
            ...binding,
            fallback: true,
            when: () => insideTheModal(modal) && binding.when?.() !== false,
          })
        )
  );
}
