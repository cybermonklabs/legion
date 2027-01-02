import type { MyReplyRow } from "@legion/contracts";
import { queryOptions } from "@tanstack/react-query";
import { api } from "../../api/client";
import { myRepliesKey } from "../../api/queries";

export function isDaemon(author: MyReplyRow["root_author"], project: string): boolean {
  return author?.kind === "session" && author.id === `legion-daemon:${project}`;
}

export const dashboardRepliesQuery = (key: string) =>
  queryOptions({
    queryKey: [...myRepliesKey, "dashboard", key],
    queryFn: () => api.listMyReplies({ issue: key, state: "unread" }),
    meta: { discardOnAccessRefusal: true },
  });
