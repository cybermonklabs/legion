import { queryOptions } from "@tanstack/react-query";

import { readChangeRun, reopenDelay, runGone } from "./run-api";

export const RUN_READS = "going-run";

export function runQuery(id: string) {
  return queryOptions({
    gcTime: 0,
    queryFn: ({ signal }) => readChangeRun(id, signal),
    queryKey: [RUN_READS, id],
    retry: (_count, error) => !runGone(error),
    retryDelay: reopenDelay,
  });
}
