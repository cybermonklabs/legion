import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useRef } from "react";

import { replaceQueryData } from "../../api/query-client";
import type { Ask, AskRead } from "../../api/types";
import { getAskThread as readAskThread } from "../ask-body/ask-writes";
import { useReadsTogether } from "../refs/reference-reads-together";
import { answeredMissing, askQuery, readTogetherOptions } from "../refs/reference-target";
import type { AskThreadQuery } from "./AskThread";
import {
  clearPendingAskThreadInvalidation,
  hasPendingAskThreadInvalidation,
} from "./ask-thread-freshness";

interface UseAskThreadReadOptions {
  readonly ask: Pick<Ask, "id" | "issue_key">;
  /** Whether the thread is read at all (`GET /api/v1/asks/{id}`). Default `true`. `AskCard` turns
   *  it on only while the card stands on screen or near it (`useQueriesOnScreen`), and a host that
   *  draws no thread and sends no such read turns it off (`useAskAnswerForm`'s `readThread`). */
  readonly enabled?: boolean;
  readonly getAskThread: (id: string) => Promise<AskRead>;
  /** Data the Inbox response already hydrated for the first render. */
  readonly initialThread?: AskRead;
  /** Timestamp of the Inbox snapshot that supplied initialThread. */
  readonly initialThreadUpdatedAt?: number;
}

/**
 * The read of an ask's thread that an ask's card (`useAskAnswerForm`) and the Inbox reading
 * pane's approval request (`ApprovalExchange`) both draw from, seeded from the Inbox's own read
 * where the host has one: the replies, the ask as it now stands, and what the card shows beside
 * them. It is shared by every view of the ask's thread - the card, its edit-version history, its
 * collapsed disclosure (`AskThreadDisclosure`), and its inline thread (`AskThread`), which the
 * approval request draws alone.
 *
 * The thread is the ask's own single read (`GET /api/v1/asks/{id}`, `askQuery`'s path), so on a
 * page that gathers its reads (`ReadTogether`) a host that reads it the client's own way
 * (`getAskThread` of `ask-writes.ts`) sends it inside the page's read of several records, under
 * this same key and with its replies, and an event's refresh of the thread goes there too
 * (`readTogetherOptions`). A host with a read of its own keeps it.
 */
export function useAskThreadRead({
  ask,
  enabled = true,
  getAskThread,
  initialThread,
  initialThreadUpdatedAt,
}: UseAskThreadReadOptions): AskThreadQuery {
  const queryClient = useQueryClient();
  // A thread invalidated while its Inbox snapshot was in flight bypasses that snapshot, and so
  // does every thread on an issue whose claim or route moved while it was in flight.
  const refreshInitialThread =
    initialThread !== undefined && hasPendingAskThreadInvalidation(queryClient, ask);
  // A view that reads this thread with no seed (the reading column's thread, `ThreadPane`) may
  // already have a read of it out, asked at a time this host cannot know: perhaps before the
  // Inbox read the seed comes from, so that it answers an older thread - the ask still open, say,
  // after the seed showed it answered. TanStack puts the seed into that read's query, which holds
  // no data yet, and leaves the read running, and its answer then replaces the seed with no
  // compare of their ages. So the host notes on its first render, before `useQuery` puts the seed
  // in, whether it seeds over such a read, and if it does, puts the seed over that read as every
  // write goes over the reads still out (`replaceQueryData`).
  const threadBeforeSeed = queryClient.getQueryState(["ask-thread", ask.id]);
  const seedsOverRead = useRef(
    initialThread !== undefined &&
      !refreshInitialThread &&
      threadBeforeSeed !== undefined &&
      threadBeforeSeed.data === undefined &&
      threadBeforeSeed.fetchStatus !== "idle"
  );
  const together = useReadsTogether();
  const threadQuery = useQuery<AskRead, Error>(
    readTogetherOptions(
      {
        enabled,
        initialData: refreshInitialThread ? undefined : initialThread,
        initialDataUpdatedAt: refreshInitialThread ? undefined : initialThreadUpdatedAt,
        queryKey: ["ask-thread", ask.id],
        queryFn: () => getAskThread(ask.id),
        staleTime: Number.POSITIVE_INFINITY,
        // Every event that refreshes the ask's own key (`askQuery`) refreshes this thread too, and
        // claim, route and assignee moves refresh the thread alone, so its answer may stand for the
        // ask's first read; the ask's answer never stands for the thread's.
        ...(getAskThread === readAskThread
          ? { meta: { ...askQuery(ask.id).meta, referenceReadAnswersSiblings: true } }
          : {}),
      },
      together
    )
  );
  // In a layout effect, so that no answer from the network lands between the commit that drew the
  // seed and this write. Cancelling the read puts its query back as it stood before that read,
  // with no data, so the seed is written after the cancel; and with a read cancelled,
  // `replaceQueryData` asks the thread again, so the next answer is of a read asked after the seed.
  useLayoutEffect(() => {
    if (!seedsOverRead.current) return;
    seedsOverRead.current = false;
    replaceQueryData<AskRead>(
      queryClient,
      ["ask-thread", ask.id],
      (current) => current ?? initialThread
    );
  }, [ask.id, initialThread, queryClient]);
  useEffect(() => {
    if (refreshInitialThread && threadQuery.data !== undefined) {
      clearPendingAskThreadInvalidation(queryClient, ask.id);
    }
  }, [ask.id, queryClient, refreshInitialThread, threadQuery.data]);
  // The Inbox lists every open ask to every person, but the ask's own read answers a reader who is
  // no party to a private project's document ask as an ask that does not exist: such a reader sees
  // the thread as the host's list row holds it now. The result is built here because TanStack
  // keeps a failed refetch's error, which neither `select`, run on data alone, nor `placeholderData`,
  // shown only while a query is pending, can replace; and it is cast because a spread of the query
  // result's union with its status fields overridden fits no single variant of that union.
  if (initialThread === undefined || !answeredMissing(threadQuery.error)) return threadQuery;
  return {
    ...threadQuery,
    data: initialThread,
    error: null,
    isError: false,
    isLoadingError: false,
    isPending: false,
    isRefetchError: false,
    isSuccess: true,
    status: "success",
  } as AskThreadQuery;
}
