import { useInboxPageSplit } from "../../components/list-pane/useInboxLayout";
import { useNavigationState, usePageAddress } from "../../lib/page-address";
import { INBOX_PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { inboxEntryState } from "./entry-state";
import { parseInboxSearch } from "./inbox-route";

export function useInboxFillsViewport(): boolean {
  const phone = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const split = useInboxPageSplit();
  const { search } = usePageAddress();
  const state = useNavigationState();
  return (
    (split ?? !phone) ||
    (parseInboxSearch(search).item !== undefined &&
      inboxEntryState(state).inboxDefaultPick !== true)
  );
}
