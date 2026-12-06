import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useRef } from "react";

import type { ReplyPageQuery } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type { Ask, AskRead, InboxRow } from "../../api/types";
import type { AskThreadQuery } from "./AskThread";
import {
  clearPendingAskThreadInvalidation,
  hasPendingAskThreadInvalidation,
} from "./ask-thread-freshness";

/**
 * Puts every ask thread the Inbox's own read carries into the cache (`["ask-thread", <id>]`), so
 * the list's one response is what each card of the drawer draws from and no card asks again for
 * a thread that response already answered. The drawer drew every row as a card before this part
 * drew one at a time (the design's Part 2, 9.1), and a card is where the seed used to land
 * (`useAskThreadRead`'s `initialThread`), so the list seeds the threads itself. The Inbox's own
 * page seeds nothing: beside the reading column the card seeds its own thread as it always did,
 * and a seed there would answer a read another surface makes for itself (`Inbox.tsx`).
 *
 * A thread the cache already holds is left as it is - it is a card's own read, or a write that
 * went over it - and so is one whose ask an event invalidated while the list was in flight
 * (`hasPendingAskThreadInvalidation`), which its card reads for itself.
 */
export function seedAskThreads(
  queryClient: QueryClient,
  rows: readonly InboxRow[] | undefined,
  updatedAt: number
): void {
  for (const row of rows ?? []) {
    const thread = row.thread;
    if (thread === undefined || thread === null) continue;
    if (queryClient.getQueryData<AskRead>(["ask-thread", row.id]) !== undefined) continue;
    if (hasPendingAskThreadInvalidation(queryClient, row)) continue;
    // The row is the ask the thread belongs to, as every card's own seed names it
    // (`ReadingPane`'s `initialThread`).
    queryClient.setQueryData<AskRead>(
      ["ask-thread", row.id],
      { ask: row, ...thread },
      { updatedAt }
    );
  }
}

interface UseAskThreadReadOptions {
  readonly ask: Pick<Ask, "id" | "issue_key">;
  /** Whether the thread is read at all (`GET /api/v1/asks/{id}`). Default `true`; a host that
   *  draws no thread and sends no such read turns it off (`useAskAnswerForm`'s `readThread`). */
  readonly enabled?: boolean;
  readonly getAskThread: (id: string, page?: ReplyPageQuery) => Promise<AskRead>;
  /** Data the Inbox response already hydrated for the first render. */
  readonly initialThread?: AskRead;
  /** Timestamp of the Inbox snapshot that supplied initialThread. */
  readonly initialThreadUpdatedAt?: number;
  /** The page the thread's replies are read in (dispatch://INFRA-6935, S10): unset, the read
   *  answers every reply under `["ask-thread", id]`, as every host of the card reads it; set, it
   *  answers the newest `repliesPage` of them under `["ask-thread", id, "replies", repliesPage]`,
   *  with how many stand before them, which Threads' opened record alone reads, and seeds from no
   *  `initialThread`. */
  readonly repliesPage?: number;
}

/**
 * The read of an ask's thread that its card draws from (`useAskAnswerForm`), seeded from the
 * Inbox's own read where the host has one: the replies, the ask as it now stands, and what the
 * card shows beside them. It is shared by every view of the ask's thread - the card, its
 * edit-version history, its collapsed disclosure (`AskThreadDisclosure`), and its inline thread
 * (`AskThread`), which the Inbox's reading column draws an approval request's replies in too.
 */
export function useAskThreadRead({
  ask,
  enabled = true,
  getAskThread,
  initialThread,
  initialThreadUpdatedAt,
  repliesPage,
}: UseAskThreadReadOptions): AskThreadQuery {
  const queryClient = useQueryClient();
  const threadKey =
    repliesPage === undefined
      ? ["ask-thread", ask.id]
      : ["ask-thread", ask.id, "replies", repliesPage];
  // A paged read is the card's own, which no Inbox snapshot seeds.
  const seed = repliesPage === undefined ? initialThread : undefined;
  // A thread invalidated while its Inbox snapshot was in flight bypasses that snapshot, and so
  // does every thread on an issue whose claim or route moved while it was in flight.
  const refreshInitialThread =
    seed !== undefined && hasPendingAskThreadInvalidation(queryClient, ask);
  // A view that reads this thread with no seed (the reading column's thread, `ThreadPane`) may
  // already have a read of it out, asked at a time this host cannot know: perhaps before the
  // Inbox read the seed comes from, so that it answers an older thread - the ask still open, say,
  // after the seed showed it answered. TanStack puts the seed into that read's query, which holds
  // no data yet, and leaves the read running, and its answer then replaces the seed with no
  // compare of their ages. So the host notes on its first render, before `useQuery` puts the seed
  // in, whether it seeds over such a read, and if it does, puts the seed over that read as every
  // write goes over the reads still out (`replaceQueryData`).
  const threadBeforeSeed = queryClient.getQueryState(threadKey);
  const seedsOverRead = useRef(
    seed !== undefined &&
      !refreshInitialThread &&
      threadBeforeSeed !== undefined &&
      threadBeforeSeed.data === undefined &&
      threadBeforeSeed.fetchStatus !== "idle"
  );
  const threadQuery = useQuery<AskRead, Error>({
    enabled,
    initialData: refreshInitialThread ? undefined : seed,
    initialDataUpdatedAt: refreshInitialThread ? undefined : initialThreadUpdatedAt,
    queryKey: threadKey,
    queryFn: () =>
      repliesPage === undefined
        ? getAskThread(ask.id)
        : getAskThread(ask.id, { replies_limit: repliesPage }),
    staleTime: Number.POSITIVE_INFINITY,
  });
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
  return threadQuery;
}
