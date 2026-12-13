import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef } from "react";

import { api } from "../../api/client";
import type { Subscriber } from "../../api/types";
import { useCachedAgentText } from "../refs/AgentName";
import { standsFailed } from "../refs/reference-target";
import { type KeyedWriteResult, useKeyedWrite } from "../writes/useKeyedWrite";
import { retryRead } from "./details-error";
import { CONTROL_LABELS } from "./page-words";

/** The sessions subscribed to an issue, and the write that takes one off. The header's "⋯" draws
 *  both, under Agents following (the design's 11.1 row 9, 11.3). */
export interface IssueSubscribers {
  /** Whether `rows.length` is a count of who is subscribed: once a read has answered, what the
   *  last answer said, kept through a later read that failed; before any has, it
   *  counts nobody, since the number would be a claim the page cannot make. */
  readonly counted: boolean;
  /** Whether the read is said as failed, with its Retry, under Agents following, which then
   *  carries no count: while it stands failed (`standsFailed`). */
  readonly error: boolean;
  /** How many times the read has failed, which keys the failure the line says
   *  (`DetailsErrorLineProps.failure`), so a read that fails again is said again. */
  readonly errorUpdateCount: number;
  /** The last failure itself, held while the read Retry sent again is out, so the header can tell
   *  a listener that is refilling from one that failed (`DetailsErrorLine`). */
  readonly failure: unknown;
  readonly fetching: boolean;
  /** Sends the read again, or joins the read that is out rather than ending it and sending
   *  another (`retryRead`). */
  readonly refetch: () => void;
  readonly rows: readonly Subscriber[];
  readonly unsubscribe: KeyedWriteResult<void, string, unknown>;
}

/** The agents that follow `issueKey`, read only once `asked` (the design's 11.4): a page whose
 *  reader never opens the "⋯" that lists them makes no such read. */
export function useIssueSubscribers(issueKey: string, asked: boolean): IssueSubscribers {
  const queryClient = useQueryClient();
  const agentText = useCachedAgentText();
  const subscribers = useQuery({
    enabled: asked,
    queryKey: ["subscribers", issueKey],
    queryFn: () => api.getIssueSubscribers(issueKey),
  });
  const rows = subscribers.data ?? [];
  // A fetch of a read that holds no answer clears its failure as it starts, while its line is
  // still drawn: that line goes on saying the failure it said, refilling or not.
  const lastFailure = useRef<unknown>(null);
  if (subscribers.error !== null) lastFailure.current = subscribers.error;
  const unsubscribe = useKeyedWrite({
    write: (sessionId: string, bounds) => api.unsubscribeIssueSession(issueKey, sessionId, bounds),
    method: "DELETE",
    inline: true,
    label: (sessionId) =>
      `${agentText.sessionText(sessionId, rows.find((row) => row.session_id === sessionId)?.title)} ${CONTROL_LABELS.unsubscribed_from} ${issueKey}`,
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["subscribers", issueKey] });
    },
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
