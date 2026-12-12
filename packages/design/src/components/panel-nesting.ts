import { createContext, type RefObject } from "react";

/** Counts `panel`, opened from inside the panel that hands this out, as part of that panel for
 *  as long as it stands open, and of every panel around that one. Answers what stops counting it. */
export type HoldPanel = (panel: HTMLElement) => () => void;

/** What the panel a panel is opened inside hands its content (`AnchoredPanel`, `PopoverPopup`):
 *  a filter panel's multi-selects, the search bar's Project and Status lists, and the controls of
 *  a popover of a page's own, with the count `usePanelDismiss` answers. Null outside every
 *  panel. */
export const EnclosingPanel = createContext<HoldPanel | null>(null);

/** An open panel, by what a dialog reads of it as it opens and at its frame: the control it hangs
 *  off, read when asked (`anchor`), and the panels opened from inside it, and from inside those,
 *  that stand open now (`HoldPanel`). */
export interface OpenPanel {
  readonly anchor: () => Element | null;
  readonly inner: ReadonlySet<HTMLElement>;
}

/** Every open panel, by its element: each shared panel (`AnchoredPanel`), each popover of
 *  `usePanelDismiss` and each Base UI popover (`PopoverPopup`). */
const openPanels = new Map<HTMLElement, OpenPanel>();

const openingHeard = new Set<(dialog: HTMLElement) => void>();

/** Every panel that stands open while its element is still to mount (`awaitPanelElement`). */
const mountingPanels = new Set<OpenPanel>();

/** What hears each panel as it is counted (`countOpenPanel`): each dialog that waits for the
 *  element of a panel of its own (`hearOwnPanelsMount`). */
const countingHeard = new Set<(panel: HTMLElement, open: OpenPanel) => void>();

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
  for (const [panel, { anchor, inner }] of openPanels) {
    if (!dialog.contains(anchor())) continue;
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
  for (const [other, { anchor, inner }] of openPanels) {
    const owns = other.contains(dialog) || dialog.contains(anchor());
    if (owns && (other === panel || inner.has(panel) || own?.inner.has(other) === true)) {
      return true;
    }
  }
  return false;
}

/**
 * Counts `panel`, open now, among the open panels by what a dialog reads of it (`open`): whether
 * a focus in it is the dialog's own (`dialogOwnsFocus`), and whether a shared panel it holds, or
 * is held by, stays open as the dialog opens (`staysOpenUnder`). It closes nothing and moves no
 * focus, so a panel whose library keeps its own focus, dismissal and Escape counts itself so: a
 * Base UI popover (`PopoverPopup`). `closeUnderDialogs` adds the shared panels' dismissal to it.
 * A dialog that waits for this panel's element hears it (`hearOwnPanelsMount`). Answers what
 * stops counting it, which takes off this count alone and not a later one of the same element.
 */
export function countOpenPanel(panel: HTMLElement, open: OpenPanel): () => void {
  openPanels.set(panel, open);
  for (const hear of [...countingHeard]) {
    hear(panel, open);
  }
  return () => {
    if (openPanels.get(panel) === open) openPanels.delete(panel);
  };
}

/**
 * Counts `panel`, open now, among the open panels (`countOpenPanel`), and closes it (`close`) as
 * a dialog opens that is not its own (`staysOpenUnder`): the one rule of both dismissal hooks,
 * `AnchoredPanel` and `usePanelDismiss`. Left open, a shared panel would stand over the dialog,
 * its layer standing over every dialog's (`AnchoredPanel`'s `PANEL_LAYER`), and a popover of
 * `usePanelDismiss` would take the dialog's Escape, which it hears wherever the focus is: either
 * way Escape would close the panel and leave the dialog, or close the dialog and leave the panel
 * standing. So the panel closes first, as at a press outside it.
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
    if (focusInPanel(panel, inner, active) && anchor instanceof HTMLElement) {
      anchor.focus({ preventScroll: true });
    }
    close();
  };
  openingHeard.add(hear);
  return () => {
    stop();
    stopCounting();
  };
}

/**
 * Counts `open` among the panels that stand open while their element is still to mount: Base UI
 * portals a popover's element in the commits after the one that opens it (`PopoverPopup`). A
 * dialog that opens in that commit, with the panel hanging off a control inside it, waits for the
 * element (`hearOwnPanelsMount`). Answers what stops counting it, which the panel calls as its
 * element is counted (`countOpenPanel`) or as it closes first.
 */
export function awaitPanelElement(open: OpenPanel): () => void {
  mountingPanels.add(open);
  return () => {
    mountingPanels.delete(open);
  };
}

/**
 * Calls `hear` each time a panel of the dialog `dialog`'s own whose element was still to mount
 * as the dialog opened (`awaitPanelElement`) is counted with the focus in it (`countOpenPanel`):
 * a panel opened in the commit that opens the dialog, whose control took the focus as it mounted,
 * after the dialog read where the focus is. Where such a panel's element comes in that commit
 * itself, the dialog finds the focus its own as it opens (`dialogOwnsFocus`). The panels waited
 * for hang off a control inside `dialog`, or inside a panel waited for and still to mount when
 * that panel is counted, as a list opened from inside it in that commit is. Read in the layout
 * phase of the commit that opens the dialog, after each panel drawn inside it has said that its
 * element is still to mount. Answers what stops hearing.
 */
export function hearOwnPanelsMount(dialog: HTMLElement, hear: () => void): () => void {
  const awaited = new Set<OpenPanel>();
  for (const mounting of mountingPanels) {
    if (dialog.contains(mounting.anchor())) awaited.add(mounting);
  }
  if (awaited.size === 0) return () => {};
  const counted = (panel: HTMLElement, open: OpenPanel) => {
    if (!awaited.has(open)) return;
    for (const mounting of mountingPanels) {
      if (panel.contains(mounting.anchor())) awaited.add(mounting);
    }
    if (focusInPanel(panel, open.inner, document.activeElement)) hear();
  };
  countingHeard.add(counted);
  return () => {
    countingHeard.delete(counted);
  };
}
