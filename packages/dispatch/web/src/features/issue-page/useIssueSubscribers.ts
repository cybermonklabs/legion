import { useQuery, useQueryClient } from "@tanstack/react-query";

import { api } from "../../api/client";
import { standsFailed } from "../../api/read-failure";
import { readerOf } from "../../api/read-purpose";
import { useReadRetry } from "../../api/read-retry";
import type { Subscriber } from "../../api/types";
import { useCachedAgentText } from "../refs/AgentName";
import { type KeyedWriteResult, useKeyedWrite } from "../writes/useKeyedWrite";
import { CONTROL_LABELS } from "./page-words";

/** The sessions subscribed to an issue, and the write that takes one off. The panel's People
 *  section draws both. */
export interface IssueSubscribers {
  /** Whether `rows.length` is a count of who is subscribed: once a read has answered, what the
   *  last answer said, kept through a later read that failed; before any has, it
   *  counts nobody, since the number would be a claim the page cannot make. */
  readonly counted: boolean;
  /** Whether the read is said as failed, with its Retry, under the Subscribers control, which
   *  then carries no count: while it stands failed (`standsFailed`). */
  readonly error: boolean;
  /** How many times the read has failed, which keys the failure the line says
   *  (`DetailsErrorLineProps.failure`), so a read that fails again is said again. */
  readonly errorUpdateCount: number;
  /** The last failure itself, held while a read of it is out (`useReadRetry`), so the panel can
   *  tell a listener that is refilling from one that failed (`DetailsErrorLine`). */
  readonly failure: unknown;
  /** The read's Retry: sends the read again, or joins the read that is out and promotes it
   *  rather than ending it and sending another (`useReadRetry`). */
  readonly retry: () => void;
  /** Whether Retry reads busy: while a read the reader waits on is out (`useReadRetry`). */
  readonly retrying: boolean;
  readonly rows: readonly Subscriber[];
  readonly unsubscribe: KeyedWriteResult<void, string, unknown>;
}

export function useIssueSubscribers(issueKey: string): IssueSubscribers {
  const queryClient = useQueryClient();
  const agentText = useCachedAgentText();
  const subscribersKey = ["subscribers", issueKey];
  const subscribers = useQuery({
    queryKey: subscribersKey,
    queryFn: (context) => readerOf(context).getIssueSubscribers(issueKey),
  });
  const rows = subscribers.data ?? [];
  // A fetch of a read that holds no answer clears its failure as it starts, while its line is
  // still drawn: that line goes on saying the failure it said, refilling or not.
  const read = useReadRetry(subscribers, subscribersKey);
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
    failure: read.error,
    retry: () => void read.retry(),
    retrying: read.retrying,
    rows,
    unsubscribe,
  };
}
