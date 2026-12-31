import { queryOptions } from "@tanstack/react-query";
import { api } from "../../api/client";
import { everyRow } from "../../api/every-row";
import { myRepliesKey } from "../../api/queries";
import type { MyRepliesResponse, MyReplyRow } from "../../api/types";

export function isDaemon(author: MyReplyRow["root_author"], project: string): boolean {
  return author?.kind === "session" && author.id === `legion-daemon:${project}`;
}

export const dashboardRepliesQuery = (key: string) =>
  queryOptions({
    queryKey: [...myRepliesKey, "dashboard", key],
    queryFn: async (): Promise<Pick<MyRepliesResponse, "rows">> => ({
      rows: await everyRow(async (offset) => {
        const { rows, total } = await api.listMyReplies({
          issue: key,
          limit: 200,
          offset,
          state: "unread",
        });
        return { items: rows, total };
      }),
    }),
  });
