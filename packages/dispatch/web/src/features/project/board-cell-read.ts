import { useInfiniteQuery } from "@tanstack/react-query";

import { type BoardCellAddress, type BoardFilters, boardPageQuery } from "../../api/board-reads";
export function useBoardCellRead(project: string, filters: BoardFilters, cell: BoardCellAddress) {
  const { data, fetchNextPage, fetchStatus, hasNextPage } = useInfiniteQuery(
    boardPageQuery(project, filters, cell)
  );
  const last = data?.pages.at(-1);
  return {
    load: async () => !(await fetchNextPage({ cancelRefetch: false })).isFetchNextPageError,
    nextOffset: hasNextPage && last !== undefined ? last.offset + last.limit : undefined,
    query: fetchStatus,
  };
}
