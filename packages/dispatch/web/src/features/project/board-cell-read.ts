import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";

import {
  type BoardCellAddress,
  type BoardFilters,
  type BoardPageParam,
  boardPageQuery,
} from "../../api/board-reads";
import { queryContinuation } from "../../components/row-paging";

const cursorOf = (param: BoardPageParam): string =>
  String(typeof param === "number" ? param : param.offset);

export function useBoardCellRead(project: string, filters: BoardFilters, cell: BoardCellAddress) {
  const queryClient = useQueryClient();
  const query = boardPageQuery(project, filters, cell);
  const read = useInfiniteQuery(query);
  return queryContinuation(
    queryClient,
    query,
    cursorOf,
    {
      data: read.data,
      fetchNextPage: () => read.fetchNextPage({ cancelRefetch: false }),
      fetchStatus: read.fetchStatus,
    },
    (page) => (page?.claimWarning === undefined ? "claimed" : "unclaimed")
  );
}
