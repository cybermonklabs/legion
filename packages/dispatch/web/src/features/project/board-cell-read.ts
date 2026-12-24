import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type RefObject, useEffect, useState } from "react";

import {
  type BoardCellAddress,
  type BoardFilters,
  boardCountQuery,
  boardPageQuery,
} from "../../api/board-reads";
import { armHeldControl } from "../../components/focus-place";
export function useBoardCellRead(
  root: RefObject<HTMLElement | null>,
  end: RefObject<HTMLElement | null>,
  project: string,
  filters: BoardFilters,
  cell: BoardCellAddress
) {
  const [mode, setMode] = useState<"count" | "page">();

  useEffect(() => {
    const node = root.current;
    if (node === null) return;
    if (typeof IntersectionObserver === "undefined") {
      setMode("page");
      return;
    }
    const observer = new IntersectionObserver(
      ([entry]) => {
        if (entry === undefined) return;
        if (entry.isIntersecting) {
          setMode("page");
          observer.disconnect();
        } else setMode("count");
      },
      { rootMargin: "0px 288px" }
    );
    observer.observe(node);
    return () => observer.disconnect();
  }, [root]);

  useQuery({
    ...boardCountQuery(project, filters, cell),
    enabled: mode === "count",
  });
  const { fetchNextPage, hasNextPage, isFetching } = useInfiniteQuery({
    ...boardPageQuery(project, filters, cell),
    enabled: mode === "page",
  });

  useEffect(() => {
    const node = end.current;
    if (
      node === null ||
      mode !== "page" ||
      !hasNextPage ||
      isFetching ||
      typeof IntersectionObserver === "undefined"
    )
      return;
    const observer = new IntersectionObserver(([entry]) => {
      if (entry?.isIntersecting !== true) return;
      if (document.activeElement === node) armHeldControl(node);
      void fetchNextPage({ cancelRefetch: false });
    });
    observer.observe(node);
    return () => observer.disconnect();
  }, [mode, end, fetchNextPage, hasNextPage, isFetching]);

  return {
    hasMore: mode === "page" && hasNextPage,
    loadingMore: isFetching,
    loadMore: fetchNextPage,
  };
}
