import { useInfiniteQuery } from "@tanstack/react-query";
import { type RefObject, useEffect } from "react";

import { type BoardCellAddress, type BoardFilters, boardPageQuery } from "../../api/board-reads";
import { armHeldControl, pressOfWrite, pressWriteOut } from "../../components/focus-place";
export function useBoardCellRead(
  end: RefObject<HTMLElement | null>,
  project: string,
  filters: BoardFilters,
  cell: BoardCellAddress
) {
  const { fetchNextPage, hasNextPage, isFetching, isFetchingNextPage } = useInfiniteQuery(
    boardPageQuery(project, filters, cell)
  );

  useEffect(() => {
    const node = end.current;
    if (node === null || !hasNextPage || isFetching || typeof IntersectionObserver === "undefined")
      return;
    const observer = new IntersectionObserver(([entry]) => {
      if (entry?.isIntersecting === true) void fetchNextPage({ cancelRefetch: false });
    });
    observer.observe(node);
    return () => observer.disconnect();
  }, [end, fetchNextPage, hasNextPage, isFetching]);

  useEffect(() => {
    const node = end.current;
    if (node === null || !isFetchingNextPage) return;
    let readOut: (() => void) | null = null;
    const arm = () => {
      armHeldControl(node);
      readOut ??= pressWriteOut(pressOfWrite());
    };
    if (document.activeElement === node) arm();
    node.addEventListener("focus", arm);
    return () => {
      node.removeEventListener("focus", arm);
      readOut?.();
    };
  }, [end, isFetchingNextPage]);

  const reading: "next-page" | "refresh" | undefined = isFetchingNextPage
    ? "next-page"
    : isFetching
      ? "refresh"
      : undefined;
  return {
    hasMore: hasNextPage,
    reading,
    loadMore: fetchNextPage,
  };
}
