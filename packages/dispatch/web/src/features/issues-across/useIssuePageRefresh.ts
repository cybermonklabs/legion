import { type InfiniteData, type QueryClient, useQueries } from "@tanstack/react-query";
import { api } from "../../api/client";
import { refreshQueries } from "../../api/query-refresh";
import type { IssuesPage, ListKey, ListPosition } from "./list-move-cache";

type Pages = InfiniteData<IssuesPage, ListPosition>;

// A title edit in board order cannot move a boundary. Keep a separately
// addressable read of each loaded cursor page for the shared event scheduler.
export function useIssuePageRefresh(client: QueryClient, listKey: ListKey, data: Pages | undefined) {
  useQueries({
    queries: data === undefined || data.pages.length < 2 || listKey[2] !== "open-rank" ||
      data.pages[0]?.next_cursor === undefined
      ? []
      : data.pages.map((page, index) => {
          const start = data.pageParams[index];
          const position = typeof start === "number" ? { offset: start } : { cursor: start.cursor };
          return {
            queryKey: ["issues-page-live", listKey[1], page.offset, start],
            initialData: page,
            gcTime: 0,
            staleTime: Number.POSITIVE_INFINITY,
            refetchOnMount: false,
            refetchOnWindowFocus: false,
            refetchOnReconnect: false,
            queryFn: async ({ signal }: { signal: AbortSignal }) => {
              const answer = await api.get(
                "/api/v2/issues", {}, { limit: page.limit, ...position, open: true, sort: "rank" }, { signal }
              );
              if (signal.aborted) return answer;
              const held = client.getQueryData<Pages>(listKey);
              if (held?.pages[index] !== page) return answer;
              if (page.next_cursor !== answer.next_cursor || page.total !== answer.total) {
                // A concurrent insertion or removal calls for a new chain.
                refreshQueries(client, [{ queryKey: listKey, exact: true }]);
              } else {
                const pages = held.pages.slice();
                pages[index] = { ...answer, offset: page.offset };
                client.setQueryData(listKey, { ...held, pages });
              }
              return answer;
            },
          };
        }),
  });
}
