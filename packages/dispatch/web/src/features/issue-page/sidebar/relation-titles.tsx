import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { referenceTargetsQuery } from "../../../api/queries";
import { EVENT_FRESH } from "../../../api/query-client";
import type { IssueDetails } from "../../../api/types";
import { useFailedReadLine } from "../../conversation/failed-read-line";
import { buildDispatchReference } from "../../refs/routes";
import { useTitlesRetry } from "../details-error";
import { neededIssues } from "../needed-issues";

export interface RelationTitles {
  readonly failedLine: ReturnType<typeof useFailedReadLine>;
  readonly statusOf: (key: string) => string | undefined;
  readonly titleOf: (key: string) => string | undefined;
}

export function useRelationTitles(
  keys: readonly string[],
  reading: boolean,
  afterRetry: Parameters<typeof useTitlesRetry>[2]
): RelationTitles {
  const queryClient = useQueryClient();
  const references = [...new Set(keys)].map((key) =>
    buildDispatchReference({ key, kind: "issue" })
  );
  const read = referenceTargetsQuery(references);
  const titles = useQuery({
    ...read,
    ...EVENT_FRESH,
    enabled: reading && references.length > 0,
    placeholderData: (before) =>
      (queryClient.getQueryState(read.queryKey)?.errorUpdateCount ?? 0) > 0 ? undefined : before,
  });
  const retry = useTitlesRetry(titles, read.queryKey, afterRetry);
  const failed = useFailedReadLine("titles of these issues", read.queryKey, {
    data: titles.data,
    isFetching: titles.isFetching,
    refetch: retry.onRetry,
  });
  const targetOf = (key: string) => {
    const reference = buildDispatchReference({ key, kind: "issue" });
    return titles.data?.targets?.find((target) => target.ref === reference);
  };
  return {
    failedLine: failed === null ? null : <div ref={retry.retryRef}>{failed}</div>,
    statusOf: (key) => targetOf(key)?.status,
    titleOf: (key) => targetOf(key)?.name,
  };
}

export function relationKeys(issue: IssueDetails): readonly string[] {
  return [
    ...(issue.parent === null ? [] : [issue.parent]),
    ...neededIssues(issue),
    ...(issue.blocks ?? []),
  ];
}

export const RELATION_TITLES_WAIT_MS = 3_000;

export function useRelationTitlesSettled(issue: IssueDetails, reading: boolean): boolean {
  const references = [...new Set(relationKeys(issue))].map((key) =>
    buildDispatchReference({ key, kind: "issue" })
  );
  const titles = useQuery({ ...referenceTargetsQuery(references), enabled: false });
  const [settledFor, setSettledFor] = useState<string | null>(null);
  const waiting = reading && references.length > 0 && settledFor !== issue.key;
  useEffect(() => {
    if (!waiting) return;
    const timer = window.setTimeout(() => setSettledFor(issue.key), RELATION_TITLES_WAIT_MS);
    return () => window.clearTimeout(timer);
  }, [issue.key, waiting]);
  const ended = titles.data !== undefined || titles.isError || titles.fetchStatus === "paused";
  if (waiting && ended) setSettledFor(issue.key);
  return !waiting || ended;
}
