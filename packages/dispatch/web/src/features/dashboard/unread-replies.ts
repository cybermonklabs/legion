import type { MyRepliesResponse, MyReplyRow } from "@legion/contracts";
import { queryOptions } from "@tanstack/react-query";
import { api, everyListRow } from "../../api/client";
import { myRepliesKey } from "../../api/queries";

export function isDaemon(author: MyReplyRow["root_author"], project: string): boolean {
  return author?.kind === "session" && author.id === `legion-daemon:${project}`;
}

export const dashboardRepliesQuery = (key: string) =>
  queryOptions({
    queryKey: [...myRepliesKey, "dashboard", key],
    queryFn: async (): Promise<MyRepliesResponse> => {
      let asOf: string | undefined;
      const rows = await everyListRow(
        async (page) => {
          const read = await api.listMyReplies({ issue: key, state: "unread", ...page });
          if (page.offset === 0) asOf = read.as_of;
          return { items: read.rows, total: read.total };
        },
        (row) => row.thread_id
      );
      return { as_of: asOf ?? "", limit: rows.length, offset: 0, rows, total: rows.length };
    },
  });
