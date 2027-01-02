import type { IssueReadV2 } from "@legion/contracts/dispatch-api-v2";

import type { IssueDetails } from "../api/types";
import { documentRow } from "./document-rows";

export function issueRead({
  artifact_count: _count,
  artifacts,
  children,
  holder_state,
  last_seen,
  open_asks,
  progress,
  route_holder,
  route_status,
  route_status_reason,
  takeable_at,
  ...issue
}: IssueDetails): IssueReadV2 {
  return {
    ...issue,
    artifacts: (artifacts ?? []).map(documentRow),
    children: children ?? [],
    open_asks: open_asks ?? [],
    progress,
    reach: {
      holder_state,
      last_seen,
      route_holder,
      route_status,
      route_status_reason,
      takeable_at,
    },
  } as IssueReadV2;
}
