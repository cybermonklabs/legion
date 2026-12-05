import { createContext, type RefObject } from "react";

import { hearDialogsOpen } from "../features/shell/useDialog";

/** Counts `panel`, opened from inside the panel that hands this out, as part of that panel for
 *  as long as it stands open, and of every panel around that one. Answers what stops counting it. */
export type HoldPanel = (panel: HTMLElement) => () => void;

/** What the panel a panel is opened inside hands its content (`AnchoredPanel`): a filter panel's
 *  multi-selects, the search bar's Project and Status lists, and the controls of a popover of a
 *  page's own, with the count `usePanelDismiss` answers. Null outside every panel. */
export const EnclosingPanel = createContext<HoldPanel | null>(null);

/** An open panel's control, focus edges and panels opened from inside it, including their open
 *  descendants (`HoldPanel`): the ownership facts read by focus release and dialog dismissal. */
interface OpenPanel {
  readonly anchorRef: RefObject<HTMLElement | null>;
  readonly focusEdges: readonly (HTMLElement | null)[] | undefined;
  readonly inner: ReadonlySet<HTMLElement>;
}

/** Every open panel, by its element: each shared panel (`AnchoredPanel`) and each popover of
 *  `usePanelDismiss`. */
const openPanels = new Map<HTMLElement, OpenPanel>();

/** Whether `target` is in the panel body or one of its sibling focus edges. */
function panelContains(panel: HTMLElement, target: Node): boolean {
  if (panel.contains(target)) return true;
  const edges = openPanels.get(panel)?.focusEdges;
  if (edges === undefined) return false;
  for (const edge of edges) if (edge?.contains(target)) return true;
  return false;
}

/**
 * Whether `target` is inside `root` or an open panel owned by it. A panel belongs to the root
 * that holds its anchor, even when its body is portalled elsewhere. Its focus edges and registered
 * `inner` panels belong there too, including descendants whose anchors stand in another portal.
 */
export function containsWithPanels(root: HTMLElement, target: EventTarget | null): boolean {
  if (!(target instanceof Node)) return false;
  if (root.contains(target)) return true;
  for (const [panel, { anchorRef, inner }] of openPanels) {
    if (!root.contains(panel) && !root.contains(anchorRef.current)) continue;
    if (panelContains(panel, target)) return true;
    for (const held of inner) if (panelContains(held, target)) return true;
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
 * where the focus is (`hearDialogsOpen`). Where the focus is in the panel, or in a panel opened
 * from inside it (`inner`), the panel hands it to its anchor first, so the dialog gives it back
 * there as it closes, and not to the body, the control that held it having gone with the panel.
 * A closing panel hears no second dialog: one opened in the same commit, around the first, closes
 * nothing more. Answers what stops counting and hearing, which the panel calls as it closes.
 *
 * `focusEdges`, when present, are the panel's sibling Tab stops. `containsWithPanels` counts them
 * as part of the panel for focus ownership.
 */
export function closeUnderDialogs(
  panel: HTMLElement,
  anchorRef: RefObject<HTMLElement | null>,
  inner: ReadonlySet<HTMLElement>,
  close: () => void,
  focusEdges?: readonly (HTMLElement | null)[]
): () => void {
  openPanels.set(panel, { anchorRef, focusEdges, inner });
  const stop = hearDialogsOpen((dialog) => {
    if (staysOpenUnder(panel, dialog)) return;
    stop();
    const active = document.activeElement;
    if (panel.contains(active) || [...inner].some((held) => held.contains(active)))
      anchorRef.current?.focus({ preventScroll: true });
    close();
  });
  return () => {
    stop();
    openPanels.delete(panel);
  };
}
