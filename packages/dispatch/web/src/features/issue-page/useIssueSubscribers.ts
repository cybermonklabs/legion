import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef } from "react";

import { api } from "../../api/client";
import { readWithinBound } from "../../api/read-bound";
import type { Subscriber } from "../../api/types";
import { useCachedAgentText } from "../refs/AgentName";
import { standsFailed } from "../refs/reference-target";
import { type KeyedWriteResult, useKeyedWrite } from "../writes/useKeyedWrite";
import { retryRead } from "./details-error";
import { CONTROL_LABELS } from "./page-words";

export interface IssueSubscribers {
  readonly counted: boolean;
  readonly error: boolean;
  readonly errorUpdateCount: number;
  readonly failure: unknown;
  readonly fetching: boolean;
  readonly refetch: () => void;
  readonly rows: readonly Subscriber[];
  readonly unsubscribe: KeyedWriteResult<void, string, unknown>;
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
  const unsubscribe = useKeyedWrite({
    write: (sessionId: string, bounds) => api.unsubscribeIssueSession(issueKey, sessionId, bounds),
    method: "DELETE",
    inline: true,
    label: (sessionId) =>
      `${agentText.sessionText(sessionId, rows.find((row) => row.session_id === sessionId)?.title)} ${CONTROL_LABELS.unsubscribed_from} ${issueKey}`,
    reread: () =>
      readWithinBound(queryClient.invalidateQueries({ queryKey: ["subscribers", issueKey] })),
  });
  return {
    counted: subscribers.data !== undefined,
    error: standsFailed(subscribers),
    errorUpdateCount: subscribers.errorUpdateCount,
    failure: subscribers.error ?? lastFailure.current,
    fetching: subscribers.fetchStatus !== "idle",
    refetch: retryRead(subscribers),
    rows,
    unsubscribe,
  };
}
