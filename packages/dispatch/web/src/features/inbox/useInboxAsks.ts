import { partialMatchKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef, useSyncExternalStore } from "react";
import { inboxWaitingOn } from "../../api/inbox-one-read";
import { hasAnswer, keptUntilFailed, readState, usePageRead } from "../../api/page-error";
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
  const queryClient = useQueryClient();
  const waitingOn = inboxWaitingOn(assignees, login);
  const query = inboxQuery(waitingOn);
  const inbox = useQuery({
    ...query,
    enabled: login !== undefined,
    placeholderData: keptUntilFailed(queryClient, query.queryKey),
  });
  const ownAsks = useQuery({ ...inboxQuery(), enabled: false }).data;
  const askCounts = useQuery({ ...myInboxCountQuery(), enabled: false }).data;
  const inboxRead = usePageRead(query.queryKey, inbox);
  const lists = queryClient
    .getQueryCache()
    .findAll({ queryKey: inboxKey })
    .map(({ queryKey }) => readState(queryClient, queryKey));
  return {
    anyAnswered: lists.some(hasAnswer),
    anyListEnded: lists.some(({ kind }) => kind !== "loading"),
    askCounts,
    asks: inboxRead.replaced ? undefined : inbox.data,
    counted: inboxRead.replaced ? inbox.data : undefined,
    choosing: inboxRead.kind === "loading" || (inbox.isPlaceholderData && !inboxRead.replaced),
    inboxRead,
    ownAsks,
    waitingOn,
  };
}
