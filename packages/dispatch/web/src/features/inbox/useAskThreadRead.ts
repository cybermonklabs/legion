import type { Ask, AskRead } from "@legion/contracts";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useLayoutEffect } from "react";
import {
  clearPendingAskThreadInvalidation,
  hasPendingAskThreadInvalidation,
} from "../../api/ask-thread-freshness";
import { replaceQueryData } from "../../api/query-client";
import { getAskThread as readAskThread } from "../ask-body/ask-writes";
import { readTogetherOptions } from "../refs/reference-queries";
import { useReadsTogether } from "../refs/reference-reads-together";
import { askQuery } from "../refs/reference-target";
import type { AskThreadQuery } from "./AskThread";

interface UseAskThreadReadOptions {
  readonly ask: Pick<Ask, "id" | "issue_key">;
  readonly enabled?: boolean;
  readonly getAskThread: (id: string) => Promise<AskRead>;
  readonly initialThread?: AskRead;
  readonly initialThreadUpdatedAt?: number;
  readonly listedThread?: AskRead;
}

export function threadWithAsk(current: AskRead, ask: Ask): AskRead {
  return {
    ...current,
    ask: {
      ...ask,
      question_document:
        ask.question_document === undefined ? current.ask.question_document : ask.question_document,
    },
  };
}

export function useAskThreadRead({
  ask,
  enabled = true,
  getAskThread,
  initialThread,
  initialThreadUpdatedAt,
  listedThread,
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
  return listedThread === undefined || threadQuery.data !== undefined
    ? threadQuery
    : drawnFromList(threadQuery, listedThread);
}

function drawnFromList(query: AskThreadQuery, listed: AskRead): AskThreadQuery {
  if (query.isError) {
    return { ...query, data: listed, isLoadingError: false, isRefetchError: true };
  }
  return {
    ...query,
    data: listed,
    error: null,
    isError: false,
    isLoading: false,
    isLoadingError: false,
    isPending: false,
    isPlaceholderData: true,
    isRefetchError: false,
    isSuccess: true,
    status: "success",
  };
}
