import { keepPreviousData, partialMatchKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef, useSyncExternalStore } from "react";
import { inboxWaitingOn } from "../../api/inbox-one-read";
import { inboxKey, inboxQuery, myInboxCountQuery } from "../../api/queries";

export function useInboxReads(): number {
  const queryClient = useQueryClient();
  const answered = useRef(0);
  const subscribe = useCallback(
    (onChange: () => void) => {
      return queryClient.getQueryCache().subscribe((event) => {
        if (event.type !== "updated" || !partialMatchKey(event.query.queryKey, inboxKey)) return;
        if (event.action.type !== "success" || event.action.manual === true) return;
        answered.current += 1;
        onChange();
      });
    },
    [queryClient]
  );
  return useSyncExternalStore(subscribe, () => answered.current);
}

export function useInboxAsks(assignees: readonly string[] | undefined, login: string | undefined) {
  const waitingOn = inboxWaitingOn(assignees, login);
  const inbox = useQuery({
    ...inboxQuery(waitingOn),
    enabled: login !== undefined,
    placeholderData: keepPreviousData,
  });
  const ownAsks = useQuery({ ...inboxQuery(), enabled: false }).data;
  const askCounts = useQuery({ ...myInboxCountQuery(), enabled: false }).data;
  return { askCounts, inbox, ownAsks, waitingOn };
}
