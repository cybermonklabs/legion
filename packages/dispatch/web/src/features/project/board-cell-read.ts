import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useEffect, useRef } from "react";

import { type BoardCellAddress, type BoardFilters, boardPageQuery } from "../../api/board-reads";
import { continuingRead } from "../../api/continued-read";
import { armHeldControl, pressOfWrite, pressWriteOut } from "../../components/focus-place";

export function useBoardCellRead(
  end: RefObject<HTMLElement | null>,
  project: string,
  filters: BoardFilters,
  cell: BoardCellAddress
) {
  const queryClient = useQueryClient();
  const query = boardPageQuery(project, filters, cell);
  const queryKey = useRef(query.queryKey);
  queryKey.current = query.queryKey;
  const { fetchNextPage, hasNextPage, isFetching, isFetchingNextPage } = useInfiniteQuery(query);

  useEffect(() => {
    const node = end.current;
    if (node === null || !hasNextPage || isFetching || typeof IntersectionObserver === "undefined")
      return;
    const next = () => void fetchNextPage({ cancelRefetch: false });
    let reported = false;
    const observer = new IntersectionObserver(([entry]) => {
      const scrolled = reported;
      reported = true;
      if (entry?.isIntersecting !== true) return;
      if (scrolled) next();
      else continuingRead(queryClient, queryKey.current, next);
    });
    observer.observe(node);
    return () => observer.disconnect();
  }, [end, fetchNextPage, hasNextPage, isFetching, queryClient]);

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
