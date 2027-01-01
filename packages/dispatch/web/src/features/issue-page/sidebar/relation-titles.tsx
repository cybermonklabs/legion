import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactElement } from "react";

import { referenceTargetsQuery } from "../../../api/queries";
import { useFailedReadLine } from "../../conversation/failed-read-line";
import { EVENT_FRESH } from "../../refs/reference-target";
import { buildDispatchReference } from "../../refs/routes";

export interface RelationTitles {
  readonly failedLine: ReactElement | null;
  readonly statusOf: (key: string) => string | undefined;
  readonly titleOf: (key: string) => string | undefined;
}

export function useRelationTitles(keys: readonly string[], reading: boolean): RelationTitles {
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
  const failedLine = useFailedReadLine("titles of these issues", read.queryKey, titles);
  const targetOf = (key: string) => {
    const reference = buildDispatchReference({ key, kind: "issue" });
    return titles.data?.targets?.find((target) => target.ref === reference);
  };
  return {
    failedLine,
    statusOf: (key) => targetOf(key)?.status,
    titleOf: (key) => targetOf(key)?.name,
  };
}
