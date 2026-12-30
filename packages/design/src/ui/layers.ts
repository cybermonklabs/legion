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
const TAB_STOPS = [
  "a[href]",
  "button",
  "input",
  "select",
  "textarea",
  "details > summary:first-of-type",
  '[contenteditable]:not([contenteditable="false"])',
  "[tabindex]",
]
  .map((control) => `${control}${IN_TAB_ORDER}`)
  .join(",");

const openModals = new Set<HTMLElement>();
const modalWatchers = new Set<() => void>();

export function innermostOf(modals: Iterable<HTMLElement>): HTMLElement | null {
  let innermost: HTMLElement | null = null;
  for (const modal of modals) {
    if (innermost === null || !modal.contains(innermost)) innermost = modal;
  }
  return innermost;
}

export function innermostModal(): HTMLElement | null {
  return innermostOf(openModals);
}

export function partsOver(modal: HTMLElement): Element[] {
  const opened = [...openModals];
  const later = opened.slice(opened.indexOf(modal) + 1);
  const popups = openPanels().filter((panel) => !opened.some((other) => other === panel));
  return [...later, ...popups].filter((part) => !part.contains(modal));
}

export function watchModals(watcher: () => void): () => void {
  modalWatchers.add(watcher);
  return () => {
    modalWatchers.delete(watcher);
  };
}

function takesFocus(control: HTMLElement): boolean {
  return (
    !control.matches(":disabled") &&
    control.closest("[inert]") === null &&
    control.checkVisibility({ visibilityProperty: true })
  );
}

function stopOfItsGroup(control: HTMLElement, backwards: boolean): boolean {
  if (!(control instanceof HTMLInputElement) || control.type !== "radio" || control.name === "") {
    return true;
  }
  const group = [
    ...document.querySelectorAll<HTMLInputElement>(`input[type="radio"]${IN_TAB_ORDER}`),
  ].filter(
    (radio) => radio.name === control.name && radio.form === control.form && takesFocus(radio)
  );
  const stop =
    group.find((radio) => radio === focused()) ??
    group.find((radio) => radio.checked) ??
    group.at(backwards ? -1 : 0);
  return stop === control;
}

function tabStopsIn(root: HTMLElement, backwards: boolean): HTMLElement[] {
  return [...root.querySelectorAll<HTMLElement>(TAB_STOPS)].filter(
    (control) => takesFocus(control) && stopOfItsGroup(control, backwards)
  );
}

function stopsAbove(modal: HTMLElement, backwards: boolean): HTMLElement[] {
  return [...document.querySelectorAll<HTMLElement>(ABOVE_MODAL)]
    .filter((part) => !modal.contains(part))
    .flatMap((part) => tabStopsIn(part, backwards))
    .filter((stop) => stop.closest(PANEL) === null);
}

function stopsBefore(control: HTMLElement, stops: readonly HTMLElement[]): number {
  return stops.filter(
    (stop) => (control.compareDocumentPosition(stop) & Node.DOCUMENT_POSITION_PRECEDING) !== 0
  ).length;
}

export function moveAcrossModal(
  modal: HTMLElement,
  active: HTMLElement,
  backwards: boolean
): boolean {
  const above = stopsAbove(modal, backwards);
  if (above.length === 0) return false;
  const inside = tabStopsIn(modal, backwards);
  const stops = [...inside, ...above];
  const at = stops.indexOf(active);
  if (at === -1 && (active === modal || !modal.contains(active))) return false;
  const next = at === -1 ? stopsBefore(active, inside) : at + 1;
  const ahead = [...stops.slice(next), ...stops.slice(0, at === -1 ? next : at)];
  if (backwards) ahead.reverse();
  if (modal.contains(active) && ahead[0] !== undefined && modal.contains(ahead[0])) return false;
  for (const stop of ahead) {
    stop.focus();
    if (focused() === stop) break;
  }
  return true;
}

function keepTabInTheRing(event: globalThis.KeyboardEvent): void {
  if (event.key !== "Tab" || event.defaultPrevented || event.ctrlKey || event.metaKey) return;
  const modal = innermostModal();
  const active = focused();
  if (modal === null || active === null) return;
  if (moveAcrossModal(modal, active, event.shiftKey)) event.preventDefault();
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
