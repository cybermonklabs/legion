import { INBOX_PHONE_VIEWPORT_QUERY, useMediaQuery } from "../../hooks/useDialog";
import { useNavigationState, usePageAddress } from "../../lib/page-address";
import { inboxEntryState } from "./entry-state";
import { parseInboxSearch } from "./inbox-route";

export function useInboxFillsViewport(): boolean {
  const phone = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const { search } = usePageAddress();
  const state = useNavigationState();
  return (
    !phone ||
    (parseInboxSearch(search).item !== undefined &&
      inboxEntryState(state).inboxDefaultPick !== true)
  );
}
