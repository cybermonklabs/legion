import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useEffect } from "react";

import {
  type BoardCellAddress,
  type BoardFilters,
  type BoardPageParam,
  boardPageQuery,
} from "../../api/board-reads";
import { armHeldControl, pressOfWrite, pressWriteOut } from "../../components/focus-place";
import { queryContinuation } from "../../components/row-paging";

const cursorOf = (param: BoardPageParam): string =>
  String(typeof param === "number" ? param : param.offset);

export function useBoardCellRead(
  end: RefObject<HTMLElement | null>,
  project: string,
  filters: BoardFilters,
  cell: BoardCellAddress
) {
  const queryClient = useQueryClient();
  const query = boardPageQuery(project, filters, cell);
  const read = useInfiniteQuery(query);
  const { isFetching, isFetchingNextPage } = read;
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
  const continuation = queryContinuation(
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
  return { ...continuation, reading };
}
