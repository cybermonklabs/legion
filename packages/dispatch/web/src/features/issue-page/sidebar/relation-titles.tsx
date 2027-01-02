import { useQuery, useQueryClient } from "@tanstack/react-query";

import { referenceTargetsQuery } from "../../../api/queries";
import { useFailedReadLine } from "../../conversation/failed-read-line";
import { EVENT_FRESH } from "../../refs/reference-queries";
import { buildDispatchReference } from "../../refs/routes";
import { useTitlesRetry } from "../details-error";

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
