import { useLocation } from "react-router-dom";

import { parseInboxSearch } from "../refs/routes";
import { PHONE_VIEWPORT_QUERY, READING_PANE_QUERY, useMediaQuery } from "../shell/useDialog";
import { inboxEntryState } from "./pane-selection";

/** Whether the address names a row the reader opened (`?item=`). A row the column chose by
 *  itself is not one the reader opened (`inboxDefaultPick` on its history entry): below the
 *  column's width the Inbox drops it from the address and shows the list. */
function useInboxItemOpened(): boolean {
  const { search, state } = useLocation();
  return (
    parseInboxSearch(search).item !== undefined && inboxEntryState(state).inboxDefaultPick !== true
  );
}

/**
 * Whether the Inbox page fills the viewport, rather than scrolling as one document, for the
 * shell and the page to size themselves by: from the reading column's width, where the list and
 * the column each scroll in themselves, and below it while the address names a row the reader
 * opened, whose reading view scrolls in a box of its own - a decision block is scrolled to its
 * section there, and an approval's Next change steps that box.
 */
export function useInboxFillsViewport(): boolean {
  const wide = useMediaQuery(READING_PANE_QUERY);
  const opened = useInboxItemOpened();
  return wide || opened;
}

/** Whether a phone shows an item the reader opened on the Inbox page: the shell's top bar and
 *  the page's heading give that item their height, and its reading view's one top line is all
 *  that stays above it (`ReadingView`). */
export function useInboxItemOnPhone(): boolean {
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const opened = useInboxItemOpened();
  return phone && opened;
}
