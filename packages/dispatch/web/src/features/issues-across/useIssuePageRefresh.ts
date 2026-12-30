import { type QueryClient, useQueries } from "@tanstack/react-query";
import {
  discardIssueListDetails,
  isIssueListRefusal,
  issueListCanRetry,
  issuePageReadsKey,
  type IssuesPages,
  type ListKey,
  readIssuesPage,
} from "../../api/issue-list";
import { refreshQueries } from "../../api/query-refresh";

export function useIssuePageRefresh(
  client: QueryClient,
  listKey: ListKey,
  data: IssuesPages | undefined
) {
  useQueries({
    queries: data === undefined || data.pages.length < 2 || listKey[2] !== "open-rank" ||
      data.pages[0]?.next_cursor === undefined
      ? []
      : data.pages.map((page, index) => {
          const start = data.pageParams[index];
          const queryKey = [...issuePageReadsKey, listKey[1], page.offset, start] as const;
          return {
            queryKey,
            initialData: page,
            gcTime: 0,
            staleTime: Number.POSITIVE_INFINITY,
            refetchOnMount: false,
            refetchOnWindowFocus: false,
            refetchOnReconnect: false,
            retry: (count: number, error: Error) => issueListCanRetry(client, queryKey, count, error),
            queryFn: async ({ signal }: { signal: AbortSignal }) => {
              try {
                const answer = await readIssuesPage(
                  page.limit, start, { open: true, sort: "rank" }, signal
                );
                if (signal.aborted) return answer;
                const held = client.getQueryData<IssuesPages>(listKey);
                if (held?.pages[index] !== page) return answer;
                if (
                  page.next_cursor !== answer.next_cursor ||
                  page.total !== answer.total ||
                  page.items?.length !== answer.items?.length ||
                  page.items?.some((issue, row) => issue.key !== answer.items?.[row]?.key)
                ) {
                  refreshQueries(client, [{ queryKey: listKey, exact: true }]);
                } else {
                  const pages = held.pages.slice();
                  pages[index] = answer;
                  client.setQueryData(listKey, { ...held, pages });
                }
                return answer;
              } catch (error) {
                if (
                  !signal.aborted &&
                  isIssueListRefusal(error) &&
                  client.getQueryData<IssuesPages>(listKey)?.pages[index] === page
                ) {
                  const list = client.getQueryCache().find({ queryKey: listKey, exact: true });
                  list?.reset();
                  list?.setState({ error, errorUpdatedAt: Date.now(), status: "error" });
                  discardIssueListDetails(client, listKey[1]);
                }
                throw error;
              }
            },
          };
        }),
  });
}
