import { useNavigationState, usePageAddress } from "../../lib/page-address";
import { READING_PANE_QUERY, useMediaQuery } from "../shell/useDialog";
import { inboxEntryState } from "./entry-state";
import { parseInboxSearch } from "./inbox-route";

export function useInboxFillsViewport(): boolean {
  const wide = useMediaQuery(READING_PANE_QUERY);
  const { search } = usePageAddress();
  const state = useNavigationState();
  return (
    wide ||
    (parseInboxSearch(search).item !== undefined &&
      inboxEntryState(state).inboxDefaultPick !== true)
  );
}
