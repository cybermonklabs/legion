import type { Subscriber } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { useRef } from "react";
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
  readonly incomplete: boolean;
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
  const lastFailure = useRef<unknown>(null);
  if (subscribers.error !== null) lastFailure.current = subscribers.error;
  const unsubscribe = useUnsubscribe(subscribedIssue(issueKey), rows);
  return {
    counted: subscribers.data !== undefined,
    error: standsFailed(subscribers),
    errorUpdateCount: subscribers.errorUpdateCount,
    failure: subscribers.error ?? lastFailure.current,
    fetching: subscribers.isFetching,
    incomplete: subscribers.data?.incomplete === true,
    refetch: retryRead(subscribers),
    rows,
    unsubscribe,
  };
}
