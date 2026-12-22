import { keepPreviousData, partialMatchKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef, useSyncExternalStore } from "react";

import { inboxKey, inboxQuery, myInboxCountQuery } from "../../api/queries";
import { inboxWaitingOn } from "./one-read";

/**
 * How many reads of the Inbox's asks (`inboxQuery`, for any `waiting_on`) Dispatch has answered
 * since the list mounted: each fetch of one that succeeded, and none of the changes a write makes
 * to its data itself - an optimistic update, a rollback - which no answer of Dispatch's is. A
 * read answered with what the data already held counts as well, though it leaves that data as it
 * was, the same array: the read the Snooze names wait for (`snoozedHere`) is often that one,
 * Dispatch confirming the moment the optimistic update already drew.
 */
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

/**
 * The Inbox's asks for whose asks the Assignee choice names (`assignees`, the address's
 * `?assignee=`; `inboxWaitingOn` maps it to `waitingOn`), from the one read, which only the page
 * and its drawer read; the list is a client-side partition of it, so an answered row leaves every
 * list of it at once, and its threads come from the same request. It is read once the sign-in read
 * has answered (`login`), as the threads are (`useInboxThreadRows`), so the two halves start in
 * one commit and send one request, and a choice naming the reader reads their own list from the
 * first request. A new choice reads its asks afresh, and while that read is out the page keeps
 * the last choice's rows narrowed by the new one (`keepPreviousData`): no field counts them and no
 * empty state speaks for them (`inbox.isPlaceholderData`).
 *
 * Beside it, read by neither, what Blocked on you counts while the list is somebody else's asks:
 * the reader's own list as the cache last held it (`ownAsks`), for the age of the oldest, and the
 * one read's counts (`askCounts`), which are the reader's whoever the list is of.
 */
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
