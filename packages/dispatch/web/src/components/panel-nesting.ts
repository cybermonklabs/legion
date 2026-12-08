import { createContext, type RefObject } from "react";

/** Counts `panel`, opened from inside the panel that hands this out, as part of that panel for
 *  as long as it stands open, and of every panel around that one. Answers what stops counting it. */
export type HoldPanel = (panel: HTMLElement) => () => void;

/** What the panel a panel is opened inside hands its content (`AnchoredPanel`): a filter panel's
 *  multi-selects, the search bar's Project and Status lists, and the controls of a popover of a
 *  page's own, with the count `usePanelDismiss` answers. Null outside every panel. */
export const EnclosingPanel = createContext<HoldPanel | null>(null);

/** An open panel, by what a dialog reads of it as it opens and at its frame: the control it hangs
 *  off, and the panels opened from inside it, and from inside those, that stand open now
 *  (`HoldPanel`). */
interface OpenPanel {
  readonly anchorRef: RefObject<HTMLElement | null>;
  readonly inner: ReadonlySet<HTMLElement>;
}

/** Every open panel, by its element: each shared panel (`AnchoredPanel`) and each popover of
 *  `usePanelDismiss`. */
const openPanels = new Map<HTMLElement, OpenPanel>();

/** What each open panel hears a dialog open by, which `closeUnderDialogs` adds and takes away. */
const openingHeard = new Set<(dialog: HTMLElement) => void>();

/** Tells every open panel that the dialog `dialog` opens: in the layout phase of the commit that
 *  opens it, before it reads where the focus is (`useDialog`), so a panel that closes then and
 *  hands the focus it holds to its anchor moves where the dialog gives the focus back as it
 *  closes (`closeUnderDialogs`). */
export function tellPanelsDialogOpens(dialog: HTMLElement): void {
  for (const hear of [...openingHeard]) {
    hear(dialog);
  }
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
  for (const [panel, { anchorRef, inner }] of openPanels) {
    if (!dialog.contains(anchorRef.current)) continue;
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
  for (const [other, { anchorRef, inner }] of openPanels) {
    const owns = other.contains(dialog) || dialog.contains(anchorRef.current);
    if (owns && (other === panel || inner.has(panel) || own?.inner.has(other) === true)) {
      return true;
    }
  }
  return false;
}

/**
 * Counts `panel`, open now, among the open panels, and closes it (`close`) as a dialog opens
 * that is not its own (`staysOpenUnder`): the one rule of both dismissal hooks, `AnchoredPanel`
 * and `usePanelDismiss`. Left open, a shared panel would stand over the dialog, its layer standing
 * over every dialog's (`AnchoredPanel`'s `PANEL_LAYER`), and a popover of `usePanelDismiss` would
 * take the dialog's Escape, which it hears wherever the focus is: either way Escape would close
 * the panel and leave the dialog, or close the dialog and leave the panel standing. So the panel
 * closes first, as at a press outside it.
 *
 * It is heard in the layout phase of the commit that opens the dialog, before the dialog reads
 * where the focus is (`tellPanelsDialogOpens`). Where the focus is in the panel, or in a panel
 * opened from inside it (`inner`), the panel hands it to its anchor first, so the dialog gives it
 * back there as it closes, and not to the body, the control that held it having gone with the
 * panel. A panel that stays open under the dialog keeps the focus it holds, which is the dialog's
 * own only where the panel is the dialog's (`dialogOwnsFocus`). A closing panel hears no second
 * dialog: one opened in the same commit, around the first, closes nothing more. Answers what
 * stops counting and hearing, which the panel calls as it closes.
 */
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
