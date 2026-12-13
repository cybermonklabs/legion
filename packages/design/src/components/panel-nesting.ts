import { createContext, type RefObject } from "react";

/** Counts `panel`, opened from inside the panel that hands this out, as part of that panel for
 *  as long as it stands open, and of every panel around that one. Answers what stops counting it. */
export type HoldPanel = ((panel: HTMLElement) => () => void) & {
  readonly element?: () => HTMLElement | null;
};

/** A portalled control keeps the ownership of the panel it was opened from. */
export const EnclosingPanel = createContext<HoldPanel | null>(null);

/** A panel's current anchor and portalled descendants define its ownership. */
export interface OpenPanel {
  readonly anchor: () => Element | null;
  readonly inner: ReadonlySet<HTMLElement>;
}

/** Open foundation panels and their portalled descendants. */
const openPanels = new Map<HTMLElement, OpenPanel>();

const openingHeard = new Set<(dialog: HTMLElement) => HTMLElement | undefined>();

const dialogOrigins = new WeakMap<HTMLElement, Element>();
const dialogOwnership = new WeakMap<HTMLElement, (node: Node | null) => boolean>();

/** Opening notifications precede Base UI's initial focus, so closed panels return to their trigger. */
export function tellPanelsDialogOpens(
  dialog: HTMLElement,
  origin?: Element | null,
  ownsNode?: (node: Node | null) => boolean
): HTMLElement | undefined {
  if (origin) dialogOrigins.set(dialog, origin);
  else dialogOrigins.delete(dialog);
  if (ownsNode) dialogOwnership.set(dialog, ownsNode);
  else dialogOwnership.delete(dialog);
  let returnTo: HTMLElement | undefined;
  for (const hear of [...openingHeard]) {
    const target = hear(dialog);
    if (target !== undefined) returnTo = target;
  }
  return returnTo;
}

/** Whether `active` is in the open panel `panel`, or in a panel opened from inside it, and from
 *  inside those (`inner`). */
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

/**
 * Whether the focus on `active` is the dialog `dialog`'s own: on a control inside its element, or
 * in a panel that is the dialog's though it is portalled to the body, outside that element. Such
 * a panel is one the dialog opened, whose anchor the dialog holds - the search bar's Filter panel
 * - or one opened from inside such a panel, and from inside those (`inner`), wherever its own
 * anchor is: the Status list of that Filter panel. A panel the dialog is drawn inside, and every
 * other panel opened from inside that one, stays open under the dialog (`staysOpenUnder`) but is
 * no panel of the dialog's: the focus there is outside it. No focus, the body and an element no
 * longer on the page are no dialog's.
 */
export function dialogOwnsFocus(dialog: HTMLElement, active: Element | null): boolean {
  if (active === null || active === document.body || !active.isConnected) return false;
  if (dialog.contains(active)) return true;
  const ownsNode = dialogOwnership.get(dialog);
  for (const [panel, { anchor, inner }] of openPanels) {
    const at = anchor();
    if (!dialog.contains(at) && ownsNode?.(at) !== true) continue;
    if (focusInPanel(panel, inner, active)) return true;
  }
  return false;
}

/**
 * Whether the open panel `panel` stays open as the dialog `dialog` opens. A panel the dialog is
 * drawn inside stays: the dialog was opened from it. So does a panel opened inside the dialog,
 * whose anchor the dialog holds: the dialog's own list, open from the commit that opens it. So do
 * the panels opened from inside such a panel, and those such a panel was opened from inside,
 * whose close would take it, and the dialog, away. Every other panel closes (`closeUnderDialogs`).
 */
function staysOpenUnder(panel: HTMLElement, dialog: HTMLElement): boolean {
  const own = openPanels.get(panel);
  const ownsNode = dialogOwnership.get(dialog);
  for (const [other, { anchor, inner }] of openPanels) {
    const origin = dialogOrigins.get(dialog);
    const target = anchor();
    const owns =
      other.contains(dialog) ||
      (origin !== undefined && other.contains(origin)) ||
      dialog.contains(target) ||
      (ownsNode !== undefined && ownsNode(target));
    if (owns && (other === panel || inner.has(panel) || own?.inner.has(other) === true)) {
      return true;
    }
  }
  return false;
}

/** Ownership is independent of Base UI's focus and dismissal engine. */
export function countOpenPanel(panel: HTMLElement, open: OpenPanel): () => void {
  openPanels.set(panel, open);
  return () => {
    if (openPanels.get(panel) === open) openPanels.delete(panel);
  };
}

/** An unrelated modal replaces the panel, keeping its trigger as the modal's return place. */
export function closeUnderDialogs(
  panel: HTMLElement,
  anchorRef: RefObject<HTMLElement | null> | (() => Element | null),
  inner: ReadonlySet<HTMLElement>,
  close: () => void
): () => void {
  const readAnchor = typeof anchorRef === "function" ? anchorRef : () => anchorRef.current;
  const stopCounting = countOpenPanel(panel, { anchor: readAnchor, inner });
  const stop = () => {
    openingHeard.delete(hear);
  };
  const hear = (dialog: HTMLElement) => {
    if (staysOpenUnder(panel, dialog)) return;
    stop();
    const active = document.activeElement;
    const anchor = readAnchor();
    const returnTo =
      focusInPanel(panel, inner, active) && anchor instanceof HTMLElement ? anchor : undefined;
    returnTo?.focus({ preventScroll: true });
    close();
    return returnTo;
  };
  openingHeard.add(hear);
  return () => {
    stop();
    stopCounting();
  };
}
