import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef } from "react";

import { api, unsubscribeIssueRequest } from "../../api/client";
import { readWithinBound } from "../../api/read-bound";
import type { Subscriber } from "../../api/types";
import { unsubscribeWriteName } from "../issue/unsubscribe-words";
import { subscribersOf, unsubscribeWrite } from "../issue/unsubscribe-write";
import { useCachedAgentText } from "../refs/AgentName";
import { standsFailed } from "../refs/reference-target";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { type ListedWrite, useListedWrite } from "../writes/useListedWrite";
import { retryRead } from "./details-error";

export interface IssueSubscribers {
  readonly counted: boolean;
  readonly error: boolean;
  readonly errorUpdateCount: number;
  readonly failure: unknown;
  readonly fetching: boolean;
  readonly refetch: () => void;
  readonly rows: readonly Subscriber[];
  readonly unsubscribe: ListedWrite<string>;
}

export function useIssueSubscribers(issueKey: string): IssueSubscribers {
  const queryClient = useQueryClient();
  const agentText = useCachedAgentText();
  const subscribers = useQuery({
    queryKey: ["subscribers", issueKey],
    queryFn: () => api.getIssueSubscribers(issueKey),
  });
  const rows = subscribers.data ?? [];
  const lastFailure = useRef<unknown>(null);
  if (subscribers.error !== null) lastFailure.current = subscribers.error;
  const reread = () =>
    readWithinBound(queryClient.invalidateQueries({ queryKey: ["subscribers", issueKey] }));
  const press = useKeyedWrite({
    ...unsubscribeWrite,
    request: (sessionId: string) => unsubscribeIssueRequest(issueKey, sessionId),
    write: (sessionId, bounds) => api.unsubscribeIssueSession(issueKey, sessionId, bounds),
    label: (sessionId) =>
      unsubscribeWriteName(
        agentText.sessionText(sessionId, rows.find((row) => row.session_id === sessionId)?.title),
        issueKey
      ),
    reread,
    subject: () => subscribersOf(issueKey),
  });
  const unsubscribe = useListedWrite(press, {
    agentOf: (sessionId) => sessionId,
    reread,
    subject: subscribersOf(issueKey),
  });
  return {
    counted: subscribers.data !== undefined,
    error: standsFailed(subscribers),
    errorUpdateCount: subscribers.errorUpdateCount,
    failure: subscribers.error ?? lastFailure.current,
    fetching: subscribers.isFetching,
    refetch: retryRead(subscribers),
    rows,
    unsubscribe,
  };
}
