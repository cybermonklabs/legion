import { useQuery } from "@tanstack/react-query";

import type { MyRepliesResponse, MyReplyRow } from "../../api/types";
import { dashboardRepliesQuery, isDaemon } from "../dashboard/useWaitingItems";
import { EVENT_FRESH } from "../refs/reference-target";

export function waitingRows(
  replies: Pick<MyRepliesResponse, "rows"> | undefined,
  project: string
): readonly MyReplyRow[] | undefined {
  return replies === undefined
    ? undefined
    : (replies.rows ?? []).filter((row) => !isDaemon(row.root_author, project));
}

export function useWaitingCount(issueKey: string, project: string): number | undefined {
  return useQuery({
    ...dashboardRepliesQuery(issueKey),
    ...EVENT_FRESH,
    select: (replies) => waitingRows(replies, project)?.length,
  }).data;
}
