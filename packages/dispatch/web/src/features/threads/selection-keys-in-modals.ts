import { type ActionBinding, DIALOG_SCOPE, useKeymap } from "../../hooks/keymap";
import { useInnermostModal } from "../../hooks/useInnermostModal";
import { selectionBarKeys } from "./quote-reply";

function insideTheModal(modal: HTMLElement): boolean {
  const selection = window.getSelection();
  if (selection === null || selection.rangeCount === 0) return false;
  return modal.contains(selection.getRangeAt(0).commonAncestorContainer);
}

export function useSelectionKeysInModals(): void {
  const modal = useInnermostModal();
  useKeymap(
    DIALOG_SCOPE,
    modal === null
      ? []
      : selectionBarKeys().map(
          (binding): ActionBinding => ({
            ...binding,
            fallback: true,
            when: () => insideTheModal(modal) && binding.when?.() !== false,
          })
        )
  );
}
