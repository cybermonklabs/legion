import { useQuery } from "@tanstack/react-query";

import { inboxQuery, whoAmIQuery } from "../../api/queries";
import type { InboxRow, MyReplyRow } from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { dashboardRepliesQuery, isDaemon } from "../dashboard/unread-replies";
import { waitingOnYou } from "../inbox/BlockedOnYou";
import { EVENT_FRESH } from "../refs/reference-target";

export function waitingRows(rows: readonly MyReplyRow[] | null, key: string): MyReplyRow[] {
  const project = issueProject(key);
  return (rows ?? []).filter((row) => row.unread && !isDaemon(row.root_author, project));
}

export function waitingAsks(
  key: string,
  asks: readonly InboxRow[],
  viewer: string | undefined
): InboxRow[] {
  return waitingOnYou(
    asks.filter((ask) => ask.issue_key === key),
    viewer
  );
}

export function useThreadsWaiting(key: string, enabled: boolean): number {
  return useThreadsWaitingRead(key, enabled) ?? 0;
}

export function useThreadsWaitingRead(key: string, enabled: boolean): number | undefined {
  const viewer = useQuery({ ...whoAmIQuery(), enabled }).data?.login;
  const replies = useQuery({ ...dashboardRepliesQuery(key), ...EVENT_FRESH, enabled });
  const inbox = useQuery({ ...inboxQuery(), enabled });
  if (!enabled) return 0;
  if (replies.data === undefined || inbox.data === undefined) {
    return replies.isError || inbox.isError ? 0 : undefined;
  }
  const asks = new Set(waitingAsks(key, inbox.data, viewer).map((ask) => ask.id));
  return (
    asks.size + waitingRows(replies.data.rows, key).filter((row) => !asks.has(row.thread_id)).length
  );
}
