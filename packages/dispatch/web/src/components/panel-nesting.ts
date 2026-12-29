import { createContext, type RefObject } from "react";

import { containsInPage } from "../features/shell/dialog-origin";

export type HoldPanel = (panel: HTMLElement) => () => void;

export const EnclosingPanel = createContext<HoldPanel | null>(null);

interface OpenPanel {
  readonly anchorRef: RefObject<HTMLElement | null>;
  readonly inner: ReadonlySet<HTMLElement>;
}

const openPanels = new Map<HTMLElement, OpenPanel>();

const openingHeard = new Set<(dialog: HTMLElement) => void>();

export function tellPanelsDialogOpens(dialog: HTMLElement): void {
  for (const hear of [...openingHeard]) {
    hear(dialog);
  }
}

function focusInPanel(
  panel: HTMLElement,
  inner: ReadonlySet<HTMLElement>,
  active: Element | null
): boolean {
  if (containsInPage(panel, active)) return true;
  for (const held of inner) {
    if (containsInPage(held, active)) return true;
  }
  return false;
}

export function dialogOwnsFocus(dialog: HTMLElement, active: Element | null): boolean {
  if (active === null || active === document.body || !active.isConnected) return false;
  if (containsInPage(dialog, active)) return true;
  for (const [panel, { anchorRef, inner }] of openPanels) {
    if (!containsInPage(dialog, anchorRef.current)) continue;
    if (focusInPanel(panel, inner, active)) return true;
  }
  return false;
}

function staysOpenUnder(panel: HTMLElement, dialog: HTMLElement): boolean {
  const own = openPanels.get(panel);
  for (const [other, { anchorRef, inner }] of openPanels) {
    const owns = containsInPage(other, dialog) || containsInPage(dialog, anchorRef.current);
    if (owns && (other === panel || inner.has(panel) || own?.inner.has(other) === true)) {
      return true;
    }
  }
  return false;
}

export function closeUnderDialogs(
  panel: HTMLElement,
  anchorRef: RefObject<HTMLElement | null>,
  inner: ReadonlySet<HTMLElement>,
  close: () => void
): () => void {
  openPanels.set(panel, { anchorRef, inner });
  const stop = () => {
    openingHeard.delete(hear);
  };
  const hear = (dialog: HTMLElement) => {
    if (staysOpenUnder(panel, dialog)) return;
    stop();
    const active = document.activeElement;
    if (focusInPanel(panel, inner, active)) anchorRef.current?.focus({ preventScroll: true });
    close();
  };
  openingHeard.add(hear);
  return () => {
    stop();
    openPanels.delete(panel);
  };
}
