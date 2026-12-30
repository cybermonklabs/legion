import { useInfiniteQuery } from "@tanstack/react-query";
import { type RefObject, useEffect } from "react";

import { type BoardCellAddress, type BoardFilters, boardPageQuery } from "../../api/board-reads";
import { armHeldControl, pressOfWrite, pressWriteOut } from "../../components/focus-place";
import { type ButtonRead, readOut } from "../../components/read-button";
export function useBoardCellRead(
  end: RefObject<HTMLElement | null>,
  project: string,
  filters: BoardFilters,
  cell: BoardCellAddress
) {
  const { error, fetchNextPage, fetchStatus, hasNextPage, isFetchingNextPage } = useInfiniteQuery(
    boardPageQuery(project, filters, cell)
  );
  const read: ButtonRead = { error, fetchStatus };
  const out = readOut(read);

  useEffect(() => {
    const node = end.current;
    if (node === null || !hasNextPage || out || typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver(([entry]) => {
      if (entry?.isIntersecting === true) void fetchNextPage({ cancelRefetch: false });
    });
    observer.observe(node);
    return () => observer.disconnect();
  }, [end, fetchNextPage, hasNextPage, out]);

  useEffect(() => {
    const node = end.current;
    if (node === null || !isFetchingNextPage) return;
    let answered: (() => void) | null = null;
    const arm = () => {
      armHeldControl(node);
      answered ??= pressWriteOut(pressOfWrite());
    };
    if (document.activeElement === node) arm();
    node.addEventListener("focus", arm);
    return () => {
      node.removeEventListener("focus", arm);
      answered?.();
    };
  }, [end, isFetchingNextPage]);

  const reading: "next-page" | "refresh" | undefined = isFetchingNextPage
    ? "next-page"
    : out
      ? "refresh"
      : undefined;
  return {
    hasMore: hasNextPage,
    read,
    reading,
    loadMore: fetchNextPage,
  };
}
