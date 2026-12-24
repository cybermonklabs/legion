import { useInfiniteQuery } from "@tanstack/react-query";
import { type RefObject, useEffect } from "react";

import { type BoardCellAddress, type BoardFilters, boardPageQuery } from "../../api/board-reads";
import { armHeldControl } from "../../components/focus-place";
export function useBoardCellRead(
  end: RefObject<HTMLElement | null>,
  project: string,
  filters: BoardFilters,
  cell: BoardCellAddress
) {
  const { fetchNextPage, hasNextPage, isFetching } = useInfiniteQuery(
    boardPageQuery(project, filters, cell)
  );

  useEffect(() => {
    const node = end.current;
    if (node === null || !hasNextPage || isFetching || typeof IntersectionObserver === "undefined")
      return;
    const observer = new IntersectionObserver(([entry]) => {
      if (entry?.isIntersecting !== true) return;
      if (document.activeElement === node) armHeldControl(node);
      void fetchNextPage({ cancelRefetch: false });
    });
    observer.observe(node);
    return () => observer.disconnect();
  }, [end, fetchNextPage, hasNextPage, isFetching]);

  return {
    hasMore: hasNextPage,
    loadingMore: isFetching,
    loadMore: fetchNextPage,
  };
}
