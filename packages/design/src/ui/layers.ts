import {
  createContext,
  type FocusEvent,
  type KeyboardEvent,
  type RefObject,
  useContext,
  useEffect,
  useRef,
  useState,
} from "react";

export type PortalContainer = HTMLElement | ShadowRoot | RefObject<HTMLElement | ShadowRoot | null>;

export const ModalPortal = createContext<{ container: PortalContainer | undefined } | null>(null);
export const MODAL_LAYER = "z-(--layer-modal)";
export const PANEL_MARKER = { "data-anchored-panel": "", "data-design-focus": "" } as const;

export function usePopupLayer(container?: PortalContainer | null) {
  const modal = useContext(ModalPortal);
  return {
    container: container === undefined ? modal?.container : container,
    layer: modal ? "z-(--layer-popup-in-modal)" : "z-(--layer-popup)",
    zIndex: modal ? "var(--layer-popup-in-modal)" : "var(--layer-popup)",
  };
}

export function stopPopupKey(event: KeyboardEvent) {
  if (!event.altKey && !event.ctrlKey && !event.metaKey && /^.$/su.test(event.key)) {
    event.stopPropagation();
  }
}

export type RestoreFocus = () => HTMLElement | false | null | undefined;

const PANEL = "[data-anchored-panel]";

function focused() {
  const active = document.activeElement;
  return active instanceof HTMLElement ? active : null;
}

export function panelWithin(positioner: Element) {
  return positioner.querySelector<HTMLElement>(PANEL);
}

export function isOwnFocusGuard({ currentTarget, target }: FocusEvent<HTMLElement>) {
  return target.parentElement === currentTarget && target.hasAttribute("data-base-ui-focus-guard");
}

export function goOnPastStuckGuard(event: FocusEvent<HTMLElement>) {
  const { currentTarget, target } = event;
  if (!isOwnFocusGuard(event) || document.activeElement !== target) return;
  const portal = currentTarget.parentElement?.id;
  const place = portal && document.querySelector(`[aria-owns="${CSS.escape(portal)}"]`);
  const next = place ? place.nextElementSibling : null;
  if (next instanceof HTMLElement && next.hasAttribute("data-base-ui-focus-guard")) next.focus();
}

function openPanels() {
  return [...document.querySelectorAll(PANEL)].filter(
    (panel) => panel.closest("[data-closed]") === null
  );
}

function focusMovedAway(invoker: HTMLElement | null, openBefore: readonly Element[]) {
  const active = focused();
  if (active === null || active === document.body || active === invoker) return false;
  const panel = active.closest(PANEL);
  return panel === null || openBefore.includes(panel);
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

const ABOVE_MODAL = [
  '[class~="z-(--layer-notice)"]',
  '[class~="z-(--layer-popup-in-modal)"]',
  '[style*="--layer-popup-in-modal"]',
].join(",");
const IN_TAB_ORDER = ':not([tabindex="-1"])';
const FOCUSABLE = [
  "a[href]",
  "button:not(:disabled)",
  "input:not(:disabled)",
  "select:not(:disabled)",
  "textarea:not(:disabled)",
  "[tabindex]",
]
  .map((control) => `${control}${IN_TAB_ORDER}`)
  .join(",");

const openModals = new Set<HTMLElement>();
const modalWatchers = new Set<() => void>();

export function innermostModal(): HTMLElement | null {
  let innermost: HTMLElement | null = null;
  for (const modal of openModals) {
    if (innermost === null || !modal.contains(innermost)) innermost = modal;
  }
  return innermost;
}

export function watchModals(watcher: () => void): () => void {
  modalWatchers.add(watcher);
  return () => {
    modalWatchers.delete(watcher);
  };
}

function focusablesIn(root: HTMLElement): HTMLElement[] {
  return [...root.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(
    (control) =>
      (control.offsetWidth > 0 || control.offsetHeight > 0) && control.closest("[hidden]") === null
  );
}

function aboveModal(modal: HTMLElement): HTMLElement[] {
  return [...document.querySelectorAll<HTMLElement>(ABOVE_MODAL)]
    .filter((part) => !modal.contains(part) && part.closest(PANEL) === null)
    .flatMap(focusablesIn);
}

export function nextAcrossModal(
  modal: HTMLElement,
  active: HTMLElement,
  backwards: boolean
): HTMLElement | null {
  const inModal = focusablesIn(modal);
  const above = aboveModal(modal);
  if (above.length === 0) return null;
  const ring = [...inModal, ...above];
  const at = ring.indexOf(active);
  if (at === -1) return null;
  const next = ring[(at + (backwards ? -1 : 1) + ring.length) % ring.length] ?? null;
  const crosses = modal.contains(active) !== (next !== null && modal.contains(next));
  return crosses || !modal.contains(active) ? next : null;
}

function keepTabInTheRing(event: globalThis.KeyboardEvent): void {
  if (event.key !== "Tab" || event.defaultPrevented || event.ctrlKey || event.metaKey) return;
  const modal = innermostModal();
  const active = focused();
  if (modal === null || active === null) return;
  const next = nextAcrossModal(modal, active, event.shiftKey);
  if (next === null) return;
  event.preventDefault();
  next.focus();
}

export function holdModal(modal: HTMLElement): () => void {
  openModals.add(modal);
  if (openModals.size === 1) document.addEventListener("keydown", keepTabInTheRing);
  for (const watcher of modalWatchers) watcher();
  return () => {
    openModals.delete(modal);
    if (openModals.size === 0) document.removeEventListener("keydown", keepTabInTheRing);
    for (const watcher of modalWatchers) watcher();
  };
}

export function useModalElement(open: boolean): (node: HTMLElement | null) => void {
  const [modal, setModal] = useState<HTMLElement | null>(null);
  useEffect(() => (open && modal !== null ? holdModal(modal) : undefined), [modal, open]);
  return setModal;
}

export function isInputMethodKey(event: globalThis.KeyboardEvent) {
  return event.isComposing || event.keyCode === 229;
}
