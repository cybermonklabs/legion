import { queryOptions, useQuery } from "@tanstack/react-query";
import { createContext, useContext } from "react";

import { api } from "../../api/client";
import { myRepliesCountQuery, myRepliesKey } from "../../api/queries";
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

export const IssueAwaitingReplyCount = createContext<string | undefined>(undefined);

export function useWaitingCount(issueKey: string, project: string): number | undefined {
  const pendingAtEntry = useContext(IssueAwaitingReplyCount) === issueKey;
  const total = useQuery({ ...myRepliesCountQuery(), ...EVENT_FRESH });
  // A cached zero from an earlier visit can predate a change in project access.
  const empty = total.isSuccess && total.data === 0 && (pendingAtEntry || total.isFetchedAfterMount);
  const count = useQuery({
    ...issueUnreadRepliesQuery(issueKey),
    ...EVENT_FRESH,
    enabled: !total.isPending && !empty,
    select: (replies) => waitingRows(replies, project)?.length,
  });
  return empty && count.dataUpdatedAt < total.dataUpdatedAt ? 0 : count.data;
}
