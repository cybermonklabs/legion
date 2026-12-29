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
  if (!event.altKey && !event.ctrlKey && !event.metaKey && /^.$/su.test(event.key)) {
    event.stopPropagation();
  }
}

export type RestoreFocus = () => HTMLElement | false | null | undefined;

const PANEL = "[data-anchored-panel]";

function focusMovedAway(invoker: HTMLElement | null) {
  const active = document.activeElement;
  if (!(active instanceof HTMLElement) || active === document.body) return false;
  const panel = active.closest(PANEL);
  return panel === null || (invoker !== null && panel.contains(invoker));
}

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
    if (focusMovedAway(invoker.current)) return false;
    const target = restoreFocusTo?.();
    if (target === false) return false;
    if (target?.isConnected && !target.closest("[hidden]")) return target;
    const next = successor.current;
    if (!invoker.current?.isConnected && next?.isConnected && !next.closest("[hidden]"))
      return next;
    return true;
  };
}

export function isInputMethodKey(event: globalThis.KeyboardEvent) {
  return event.isComposing || event.keyCode === 229;
}
