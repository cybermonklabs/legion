import { hashKey, partialMatchKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useLayoutEffect, useRef, useSyncExternalStore } from "react";

import { approvalDocumentReadKeys } from "../../api/other-reads";
import {
  hasAnswer,
  keptUntilFailed,
  readState,
  usePageRead,
  useRefusedReads,
} from "../../api/page-error";
import { inboxKey, inboxQuery, myInboxCountQuery } from "../../api/queries";
import { watchListItemRecovery } from "../../api/query-client";
import type { InboxRow } from "../../api/types";
import { readRefusedItem } from "../refs/refused-item-read";
import { inboxRowReadKeys } from "./list-row";
import { inboxWaitingOn } from "./one-read";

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

function* inboxAskReadKeys(asks: readonly InboxRow[]) {
  for (const ask of asks) {
    const keys = inboxRowReadKeys({ ask, kind: "ask" });
    yield* keys.filter(([kind]) => kind !== "artifact");
    yield* keys.filter(([kind]) => kind === "artifact");
    for (const document of ask.approval?.documents ?? []) {
      if (document.address !== undefined) yield* approvalDocumentReadKeys(document);
    }
  }
}

export function useInboxAsks(assignees: readonly string[] | undefined, login: string | undefined) {
  const queryClient = useQueryClient();
  const waitingOn = inboxWaitingOn(assignees, login);
  const query = inboxQuery(waitingOn);
  const listHash = hashKey(query.queryKey);
  useLayoutEffect(() => {
    if (login === undefined) return;
    return watchListItemRecovery(queryClient, listHash, inboxAskReadKeys, (key) =>
      readRefusedItem(queryClient, key)
    );
  }, [listHash, login, queryClient]);
  const inbox = useQuery({
    ...query,
    enabled: login !== undefined,
    placeholderData: keptUntilFailed(queryClient, query.queryKey),
  });
  const ownQuery = inboxQuery();
  const countQuery = myInboxCountQuery();
  const ownAsks = useQuery({ ...ownQuery, enabled: false }).data;
  const askCounts = useQuery({ ...countQuery, enabled: false }).data;
  const refused = useRefusedReads();
  const inboxRead = usePageRead(query.queryKey, inbox);
  const lists = queryClient
    .getQueryCache()
    .findAll({ queryKey: inboxKey })
    .map(({ queryKey }) => readState(queryClient, queryKey));
  return {
    anyAnswered: lists.some(hasAnswer),
    anyListEnded: lists.some(({ kind }) => kind !== "loading"),
    askCounts: refused([countQuery.queryKey]) ? undefined : askCounts,
    asks: inboxRead.replaced ? undefined : inbox.data,
    choosing: inboxRead.kind === "loading" || (inbox.isPlaceholderData && !inboxRead.replaced),
    inboxRead,
    ownAsks: refused([ownQuery.queryKey]) ? undefined : ownAsks,
    waitingOn,
  };
}
