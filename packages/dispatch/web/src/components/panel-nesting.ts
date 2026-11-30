import { createContext } from "react";

/** Counts `panel`, opened from inside the panel that hands this out, as part of that panel for
 *  as long as it stands open, and of every panel around that one. Answers what stops counting it. */
export type HoldPanel = (panel: HTMLElement) => () => void;

/** What the panel a panel is opened inside hands its content (`AnchoredPanel`): a filter panel's
 *  multi-selects, the search bar's Project and Status lists, and the controls of a popover of a
 *  page's own, with the count `usePanelDismiss` answers. Null outside every panel. */
export const EnclosingPanel = createContext<HoldPanel | null>(null);
