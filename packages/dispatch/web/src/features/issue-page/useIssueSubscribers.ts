import type { Subscriber } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { api, subscribersIn } from "../../api/client";
import { subscribedIssue, useUnsubscribe } from "../issue/useUnsubscribe";
import { standsFailed } from "../refs/reference-target";
import type { ListedWrite } from "../writes/useListedWrite";
import { retryRead } from "./details-error";

export interface IssueSubscribers {
  readonly counted: boolean;
  readonly error: boolean;
  readonly errorUpdateCount: number;
  readonly failure: unknown;
  readonly fetching: boolean;
  readonly refetch: () => void;
  readonly rows: readonly Subscriber[];
  readonly unsubscribe: ListedWrite;
}

export function useIssueSubscribers(issueKey: string, enabled = true): IssueSubscribers {
  const subscribers = useQuery({
    enabled,
    queryKey: ["subscribers", issueKey],
    queryFn: () => api.getIssueSubscribers(issueKey),
  });
  const rows = subscribersIn(subscribers.data);
  const unsubscribe = useUnsubscribe(subscribedIssue(issueKey), rows);
  return {
    counted: subscribers.data !== undefined,
    error: standsFailed(subscribers),
    errorUpdateCount: subscribers.errorUpdateCount,
    failure: subscribers.error,
    fetching: subscribers.fetchStatus !== "idle",
    refetch: retryRead(subscribers),
    rows,
    unsubscribe,
  };
}
