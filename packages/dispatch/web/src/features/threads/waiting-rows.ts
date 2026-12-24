import { queryOptions, useQuery } from "@tanstack/react-query";

import { api } from "../../api/client";
import { myRepliesKey } from "../../api/queries";
import type { MyRepliesResponse, MyReplyRow } from "../../api/types";
import { EVENT_FRESH } from "../refs/reference-target";

export const issueUnreadRepliesQuery = (key: string) =>
  queryOptions({
    queryKey: [...myRepliesKey, "dashboard", key],
    queryFn: () => api.listMyReplies({ issue: key, state: "unread" }),
  });

export function isDaemon(author: MyReplyRow["root_author"], project: string): boolean {
  return author?.kind === "session" && author.id === `legion-daemon:${project}`;
}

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
    ...issueUnreadRepliesQuery(issueKey),
    ...EVENT_FRESH,
    select: (replies) => waitingRows(replies, project)?.length,
  }).data;
}
