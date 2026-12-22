import { createContext, type KeyboardEvent, type RefObject, useContext, useRef } from "react";

export type PortalContainer = HTMLElement | ShadowRoot | RefObject<HTMLElement | ShadowRoot | null>;

export const ModalPortal = createContext<{ container: PortalContainer | undefined } | null>(null);
export const MODAL_LAYER = "z-(--layer-modal)";
export const PANEL_MARKER = { "data-anchored-panel": "", "data-design-focus": "" } as const;

export function usePopupLayer(container?: PortalContainer | null) {
  const modal = useContext(ModalPortal);
  return {
    container: container === undefined ? modal?.container : container,
    layer: modal ? "z-(--layer-popup-in-modal)" : "z-(--layer-popup)",
  };
}

export function stopPopupKey(event: KeyboardEvent) {
  // Keep typeahead and native text entry intact, but do not run a document shortcut as well.
  if (!event.altKey && !event.ctrlKey && !event.metaKey && /^.$/su.test(event.key)) {
    event.stopPropagation();
  }
}

export type RestoreFocus = () => HTMLElement | false | null | undefined;

export function usePopupFinalFocus(open: boolean, restoreFocusTo?: RestoreFocus) {
  const wasOpen = useRef(false);
  const invoker = useRef<HTMLElement | null>(null);
  const successor = useRef<HTMLElement | null>(null);
  if (open && !wasOpen.current && typeof document !== "undefined") {
    const active = document.activeElement;
    invoker.current = active instanceof HTMLElement ? active : null;
    successor.current = invoker.current?.closest<HTMLElement>("[data-dialog-return]") ?? null;
  }
  wasOpen.current = open;

  return () => {
    const target = restoreFocusTo?.();
    if (target === false) return false;
    if (target?.isConnected && !target.closest("[hidden]")) return target;
    // A write may remove the trigger. For ordinary dismissal Base UI knows whether focus moved.
    const next = successor.current;
    if (!invoker.current?.isConnected && next?.isConnected && !next.closest("[hidden]"))
      return next;
    return true;
  };
}

export function isInputMethodKey(event: globalThis.KeyboardEvent) {
  // WebKit can deliver the Escape that ends IME composition with isComposing already false.
  return event.isComposing || event.keyCode === 229;
}
