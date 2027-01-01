import { useInboxPhonePage } from "../../components/list-pane/useInboxLayout";
import { useNavigationState, usePageAddress } from "../../lib/page-address";
import { inboxEntryState } from "./entry-state";
import { parseInboxSearch } from "./inbox-route";

export function useInboxFillsViewport(): boolean {
  const phone = useInboxPhonePage();
  const { search } = usePageAddress();
  const state = useNavigationState();
  return (
    !phone ||
    (parseInboxSearch(search).item !== undefined &&
      inboxEntryState(state).inboxDefaultPick !== true)
  );
}
