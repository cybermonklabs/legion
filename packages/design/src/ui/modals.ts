import { useEffect, useState } from "react";
import { focused, NOTICE_CLASS, openPanels, PANEL, POPUP_IN_MODAL } from "./layers";

const ABOVE_MODAL = `[class~="${NOTICE_CLASS}"],${POPUP_IN_MODAL}`;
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

function keepTabInTheRing(event: KeyboardEvent): void {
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
