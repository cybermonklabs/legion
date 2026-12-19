import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import { EVENT_FRESH } from "../refs/reference-target";
import { buildDispatchReference } from "../refs/routes";

/** What waits on this issue, under the Blocks row's backlink key and event freshness rules. */
export function historyBlockingQuery(issueKey: string) {
  const reference = buildDispatchReference({ key: issueKey, kind: "issue" });
  return queryOptions({
    queryFn: () => api.getReferences(reference, { kind: "blocked_by" }),
    queryKey: ["references", "to", reference, "blocked_by"],
    ...EVENT_FRESH,
  });
}
