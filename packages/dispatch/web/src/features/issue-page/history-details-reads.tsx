import { focusManager, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { issueStepsQuery } from "../../api/queries";
import { ownQuery } from "../../api/query-refresh";
import { historyBlockingQuery } from "./history-blocking";
import { historyLogQuery } from "./history-log";
import { useMarginSections } from "./useMarginSections";

/** The exact reads Details makes when a recognized history turn opens it, started before its
 *  code arrives. These are one-shot reads, not enabled observers that would keep reading after
 *  the reader closes Details. Its mounted history owns all later catch-up reads and timers: the
 *  catch-up still reads the steps once as it starts (`useCatchUp`), since this reader leaves the
 *  page with the route chunk's arrival as it does with the address, and so cannot hand it on. */
export function HistoryDetailsReads({ issueKey }: { readonly issueKey: string }): null {
  const client = useQueryClient();
  // Only the opening's section state decides these one-shot reads. Later section changes are
  // the mounted panel's, whose gate also checks whether Details is open.
  const developmentOpen = useRef(useMarginSections().isOpen("development")).current;
  useQuery({ ...issueStepsQuery(issueKey), enabled: false, retry: false });
  useEffect(() => {
    void client.prefetchInfiniteQuery(historyLogQuery(issueKey));
    // The steps go through the catch-up's own scheduler, and only on a shown page, as it reads.
    if (!focusManager.isFocused()) return;
    const owner = ownQuery(client, issueStepsQuery(issueKey).queryKey, () => undefined);
    owner.read();
    owner.stop();
  }, [client, issueKey]);
  useEffect(() => {
    if (developmentOpen) void client.prefetchQuery(historyBlockingQuery(issueKey));
  }, [client, developmentOpen, issueKey]);
  return null;
}
