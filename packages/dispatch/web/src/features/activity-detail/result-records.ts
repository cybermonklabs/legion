import type { IssueReadV2 } from "@legion/contracts/dispatch-api-v2";
import { type UseQueryResult, useQueries, useQueryClient } from "@tanstack/react-query";
import type { DispatchEvent } from "../../api/types";
import { accessRefusal, issueAtQuery, issueRecordQuery, readableData } from "./detail-read";

const MOST_ANCESTORS = 20;

export interface EventReads {
  readonly events: readonly DispatchEvent[];
  readonly failed: UseQueryResult<readonly DispatchEvent[]> | null;
  readonly pending: boolean;
}

export function eventReads(reads: readonly UseQueryResult<readonly DispatchEvent[]>[]): EventReads {
  return {
    events: reads.flatMap((read) => readableData(read) ?? []),
    failed: reads.find((read) => read.isError && !accessRefusal(read.error)) ?? null,
    pending: reads.some((read) => read.isPending),
  };
}

export function useAncestorRecords(keys: readonly string[], moment: string | null): EventReads {
  const client = useQueryClient();
  const seen = new Set(keys);
  const ancestors: string[] = [];
  const frontier = [...keys];
  for (
    let next = frontier.shift();
    next !== undefined && ancestors.length < MOST_ANCESTORS;
    next = frontier.shift()
  ) {
    const state = client.getQueryState<IssueReadV2>(issueAtQuery(next, moment).queryKey);
    const parent = state === undefined ? null : (readableData(state)?.parent ?? null);
    if (parent === null || seen.has(parent)) continue;
    seen.add(parent);
    ancestors.push(parent);
    frontier.push(parent);
  }
  const walking = useQueries({
    combine: (reads) => reads.some((read) => read.isPending),
    queries: [...keys, ...ancestors].map((key) => issueAtQuery(key, moment)),
  });
  const records = useQueries({
    combine: eventReads,
    queries: ancestors.map((key) => issueRecordQuery(key, moment)),
  });
  return { ...records, pending: walking || records.pending };
}
