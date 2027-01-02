import {
  createContext,
  type FocusEvent,
  type KeyboardEvent,
  type RefObject,
  useContext,
  useRef,
} from "react";

export type PortalContainer = HTMLElement | ShadowRoot | RefObject<HTMLElement | ShadowRoot | null>;

export const ModalPortal = createContext<{ container: PortalContainer | undefined } | null>(null);
export const PopupContainer = createContext<HTMLElement | undefined>(undefined);
export const MODAL_LAYER = "z-(--layer-modal)";
export const NOTICE_CLASS = "z-(--layer-notice)";
export const NOTICE_LAYER = `${NOTICE_CLASS} in-[body:has([data-anchored-panel]:not([aria-modal])):not(:has([data-anchored-panel][aria-modal]:not([data-closed])))]:z-(--layer-notice-under-list)`;
export const PANEL_MARKER = { "data-anchored-panel": "", "data-design-focus": "" } as const;

const POPUP_IN_MODAL_LAYER = "z-(--layer-popup-in-modal)";
export const POPUP_IN_MODAL = `[class~="${POPUP_IN_MODAL_LAYER}"],[style*="--layer-popup-in-modal"]`;

export function usePopupLayer(container?: PortalContainer | null) {
  const modal = useContext(ModalPortal);
  const outsideModal = useContext(PopupContainer);
  const inherited = modal ? modal.container : outsideModal;
  return {
    container: container === undefined ? inherited : container,
    layer: modal ? POPUP_IN_MODAL_LAYER : "z-(--layer-popup)",
    zIndex: modal ? "var(--layer-popup-in-modal)" : "var(--layer-popup)",
  };
}

export function stopPopupKey(event: KeyboardEvent) {
  if (!event.altKey && !event.ctrlKey && !event.metaKey && /^.$/su.test(event.key)) {
    event.stopPropagation();
  }
}

export type RestoreFocus = () => HTMLElement | false | null | undefined;

export const PANEL = "[data-anchored-panel]";
const OPEN_MODAL = "[aria-modal]:not([data-closed])";

export function focused() {
  const active = document.activeElement;
  return active instanceof HTMLElement ? active : null;
}

export function panelWithin(positioner: HTMLElement) {
  return positioner.matches(PANEL) ? positioner : positioner.querySelector<HTMLElement>(PANEL);
}

const FOCUS_GUARD = "[data-base-ui-focus-guard]";

export function isPopupStop(element: Element) {
  return element.matches(`${FOCUS_GUARD}, span[aria-owns]`);
}

export function isOwnFocusGuard({ currentTarget, target }: FocusEvent<HTMLElement>) {
  return target.parentElement === currentTarget && target.matches(FOCUS_GUARD);
}

export function goOnPastStuckGuard(event: FocusEvent<HTMLElement>) {
  const { currentTarget, target } = event;
  if (!isOwnFocusGuard(event) || document.activeElement !== target) return;
  const portal = currentTarget.parentElement?.id;
  const place = portal && document.querySelector(`[aria-owns="${CSS.escape(portal)}"]`);
  const next = place ? place.nextElementSibling : null;
  if (next instanceof HTMLElement && next.matches(FOCUS_GUARD)) next.focus();
}

export function openPanels() {
  return [...document.querySelectorAll(PANEL)].filter(
    (panel) => panel.closest("[data-closed]") === null
  );
}

function focusMovedAway(invoker: HTMLElement | null, openBefore: readonly Element[]) {
  const active = focused();
  if (active === null || active === document.body || active === invoker) return false;
  const panel = active.closest(PANEL);
  return panel === null || openBefore.includes(panel) || panel.matches(OPEN_MODAL);
}

export function usePopupFinalFocus(open: boolean, restoreFocusTo?: RestoreFocus) {
  const wasOpen = useRef(false);
  const invoker = useRef<HTMLElement | null>(null);
  const successor = useRef<HTMLElement | null>(null);
  const openBefore = useRef<Element[]>([]);
  if (open && !wasOpen.current && typeof document !== "undefined") {
    invoker.current = focused();
    successor.current = invoker.current?.closest<HTMLElement>("[data-dialog-return]") ?? null;
    openBefore.current = openPanels();
  }
  wasOpen.current = open;

  return () => {
    if (focusMovedAway(invoker.current, openBefore.current)) return false;
    const target = restoreFocusTo?.();
    if (target === false) return false;
    if (target?.isConnected && !target.closest("[hidden]")) return target;
    const next = successor.current;
    if (!invoker.current?.isConnected && next?.isConnected && !next.closest("[hidden]"))
      return next;
    const active = focused();
    return active === null || active === document.body || active !== invoker.current;
  };
}

export function isInputMethodKey(event: globalThis.KeyboardEvent) {
  return event.isComposing || event.keyCode === 229;
}
