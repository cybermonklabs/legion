import { queryOptions } from "@tanstack/react-query";
import { RUN_READS, undoLeft } from "../../../api/run-refresh";
import { readChangeRun, reopenDelay, runGone } from "./run-api";

export const CONVERSATION_READS = "going-conversations";

export function runQuery(id: string) {
  return queryOptions({
    gcTime: 0,
    queryFn: ({ signal }) => readChangeRun(id, signal),
    queryKey: [RUN_READS, id],
    refetchOnMount: (query) => (undoLeft(query.state.data) ? "always" : true),
    retry: (_count, error) => !runGone(error),
    retryDelay: reopenDelay,
  });
}
