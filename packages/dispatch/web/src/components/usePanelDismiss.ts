import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import { dialogOpenWithin } from "../features/shell/useDialog";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { closeUnderDialogs, type HoldPanel } from "./panel-nesting";

export interface PanelDismissOptions {
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly panelRef: RefObject<HTMLElement | null>;
  readonly triggerRef: RefObject<HTMLElement | null>;
  /** The closest ancestor that owns dialogs opened by sibling controls, if any. */
  readonly dialogScope?: string;
}

export function usePanelDismiss({
  dialogScope,
  onOpenChange,
  open,
  panelRef,
  triggerRef,
}: PanelDismissOptions): HoldPanel {
  const [inner] = useState(() => new Set<HTMLElement>());
  const hold = useCallback<HoldPanel>(
    (panel) => {
      inner.add(panel);
      return () => {
        inner.delete(panel);
      };
    },
    [inner]
  );
  const close = useRef(onOpenChange);
  close.current = onOpenChange;
  useLayoutEffect(() => {
    const panel = panelRef.current;
    if (!open || panel === null) return;
    const scope = dialogScope === undefined ? null : panel.closest(dialogScope);
    return closeUnderDialogs(panel, triggerRef, inner, () => close.current(false), scope);
  }, [dialogScope, inner, open, panelRef, triggerRef]);
  useEffect(() => {
    if (!open) return;
    const closeOnEscape = (event: KeyboardEvent) => {
      if (inputMethodKey(event)) return;
      if (event.key !== "Escape") return;
      const panel = panelRef.current;
      const scope = dialogScope === undefined ? null : (panel?.closest(dialogScope) ?? null);
      if (dialogOpenWithin([panel, scope, ...inner])) return;
      event.stopPropagation();
      onOpenChange(false);
      triggerRef.current?.focus();
    };
    const closeOnOutsidePointerDown = (event: PointerEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (triggerRef.current?.contains(target) || panelRef.current?.contains(target)) return;
      for (const held of inner) if (held.contains(target)) return;
      onOpenChange(false);
    };
    document.addEventListener("keydown", closeOnEscape);
    document.addEventListener("pointerdown", closeOnOutsidePointerDown);
    return () => {
      document.removeEventListener("keydown", closeOnEscape);
      document.removeEventListener("pointerdown", closeOnOutsidePointerDown);
    };
  }, [dialogScope, inner, onOpenChange, open, panelRef, triggerRef]);
  return hold;
}
