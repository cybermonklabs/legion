import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useLayoutEffect } from "react";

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
  readonly enabled?: boolean;
  readonly getAskThread: (id: string) => Promise<AskRead>;
  readonly initialThread?: AskRead;
  readonly initialThreadUpdatedAt?: number;
}

export function useAskThreadRead({
  ask,
  enabled = true,
  getAskThread,
  initialThread,
  initialThreadUpdatedAt,
}: UseAskThreadReadOptions): AskThreadQuery {
  const queryClient = useQueryClient();
  const refreshInitialThread =
    initialThread !== undefined && hasPendingAskThreadInvalidation(queryClient, ask);
  const threadBeforeSeed = queryClient.getQueryState(["ask-thread", ask.id]);
  const seed = refreshInitialThread ? undefined : initialThread;
  const seedExisting =
    seed !== undefined && threadBeforeSeed !== undefined && threadBeforeSeed.data === undefined;
  const together = useReadsTogether();
  const threadQuery = useQuery<AskRead, Error>(
    readTogetherOptions(
      {
        enabled,
        initialData: threadBeforeSeed === undefined ? seed : undefined,
        initialDataUpdatedAt: initialThreadUpdatedAt,
        placeholderData: seedExisting ? seed : undefined,
        queryKey: ["ask-thread", ask.id],
        queryFn: () => getAskThread(ask.id),
        staleTime: Number.POSITIVE_INFINITY,
        ...(getAskThread === readAskThread
          ? { meta: { ...askQuery(ask.id).meta, referenceReadAnswersSiblings: true } }
          : {}),
      },
      together
    )
  );
  useLayoutEffect(() => {
    if (!seedExisting) return;
    const queryKey = ["ask-thread", ask.id];
    const state = queryClient.getQueryState(queryKey);
    if (state?.data !== undefined) return;
    if (state?.fetchStatus !== "idle") {
      replaceQueryData<AskRead>(queryClient, queryKey, (current) => current ?? seed);
    } else {
      queryClient.setQueryData(queryKey, seed, { updatedAt: initialThreadUpdatedAt });
    }
  }, [ask.id, initialThreadUpdatedAt, queryClient, seed, seedExisting]);
  useEffect(() => {
    if (refreshInitialThread && threadQuery.data !== undefined) {
      clearPendingAskThreadInvalidation(queryClient, ask.id);
    }
  }, [ask.id, queryClient, refreshInitialThread, threadQuery.data]);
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
