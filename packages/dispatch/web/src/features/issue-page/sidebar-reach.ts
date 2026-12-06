import { placeInView } from "../doc/readers-place";
import { firstUsableControlIn } from "./usable-control";

/** The box the sidebar's groups stand in (`issue/IssueSidebar.tsx`). */
const SIDEBAR = "[data-issue-sidebar]";

/** The control that opens the folded sidebar, where the page folds it to one line of its group
 *  names (from 761 to 1279 px, `SidebarFold`). */
const FOLD = "[data-sidebar-fold] button[aria-controls]";

/** Opens the sidebar where the page has folded it to one line of its group names, from 761 to
 *  1279 px (`SidebarFold`), as a reader's press of that line does: what a key or an address
 *  opens in the sidebar is drawn inside the fold, and is drawn nowhere while it is shut. Does
 *  nothing at every other width, where the groups are always drawn. */
export function openSidebarFold(): void {
  const fold = document.querySelector<HTMLElement>(FOLD);
  if (fold !== null && fold.getAttribute("aria-expanded") === "false") fold.click();
}

/**
 * Opens the sidebar at the row `label` names and presses the first control of it that takes a
 * press: the header's "⋯" reaches the Parent row's editor this way (the design's 11.3), as a
 * reader does. A link in the row is no control of it - the Parent row draws the parent's link
 * before its own control - so the press passes over the links, which would leave the page
 * rather than open the row (`firstUsableControlIn`). Where the page has folded the groups away,
 * the fold opens first; the row is reached two frames on, after the groups have mounted.
 */
export function openSidebarRow(label: string): void {
  openSidebarFold();
  requestAnimationFrame(() =>
    requestAnimationFrame(() => {
      const row = document.querySelector<HTMLElement>(`${SIDEBAR} [data-sidebar-row="${label}"]`);
      if (row === null) return;
      placeInView(row, { block: "nearest" });
      firstUsableControlIn(row)?.click();
    })
  );
}
