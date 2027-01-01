import {
  createContext,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

export type HoldPanel = (panel: HTMLElement) => () => void;

export const EnclosingPanel = createContext<HoldPanel | null>(null);

interface OpenPanel {
  readonly anchorRef: RefObject<HTMLElement | null>;
  readonly inner: ReadonlySet<HTMLElement>;
}

const openPanels = new Map<HTMLElement, OpenPanel>();

export function panelOf(trigger: Element): HTMLElement | null {
  for (const [panel, { anchorRef }] of openPanels) {
    if (anchorRef.current === trigger) return panel;
  }
  return null;
}

export function openerAround(element: Element): Element {
  for (const [panel, { anchorRef }] of openPanels) {
    if (panel.contains(element)) return anchorRef.current ?? element;
  }
  return element;
}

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
  if (panel.contains(active)) return true;
  for (const held of inner) {
    if (held.contains(active)) return true;
  }
  return false;
}

export function dialogOwnsFocus(dialog: HTMLElement, active: Element | null): boolean {
  if (active === null || active === document.body || !active.isConnected) return false;
  if (dialog.contains(active)) return true;
  for (const [panel, { anchorRef, inner }] of openPanels) {
    if (!dialog.contains(anchorRef.current)) continue;
    if (focusInPanel(panel, inner, active)) return true;
  }
  return false;
}

function staysOpenUnder(panel: HTMLElement, dialog: HTMLElement): boolean {
  const own = openPanels.get(panel);
  for (const [other, { anchorRef, inner }] of openPanels) {
    const owns = other.contains(dialog) || inner.has(dialog) || dialog.contains(anchorRef.current);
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
  close: () => void,
  dialogScope?: Element | null
): () => void {
  openPanels.set(panel, { anchorRef, inner });
  const stop = () => {
    openingHeard.delete(hear);
  };
  const hear = (dialog: HTMLElement) => {
    if (dialogScope?.contains(dialog) || staysOpenUnder(panel, dialog)) return;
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

export function usePanelNesting(
  panel: HTMLElement | null,
  anchorRef: RefObject<HTMLElement | null>,
  closeUnderDialog: () => void
): { readonly hold: HoldPanel; readonly inner: ReadonlySet<HTMLElement> } {
  const enclosing = useContext(EnclosingPanel);
  const [inner] = useState(() => new Set<HTMLElement>());
  const close = useRef(closeUnderDialog);
  close.current = closeUnderDialog;
  const hold = useCallback<HoldPanel>(
    (held) => {
      inner.add(held);
      const release = enclosing?.(held);
      return () => {
        inner.delete(held);
        release?.();
      };
    },
    [enclosing, inner]
  );
  useLayoutEffect(() => (panel === null ? undefined : enclosing?.(panel)), [enclosing, panel]);
  useLayoutEffect(
    () =>
      panel === null
        ? undefined
        : closeUnderDialogs(panel, anchorRef, inner, () => close.current()),
    [anchorRef, inner, panel]
  );
  return { hold, inner };
}
