import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useEffect } from "react";

import {
  type BoardCellAddress,
  type BoardFilters,
  type BoardPageParam,
  boardPageQuery,
} from "../../api/board-reads";
import { queryContinuation } from "../../components/row-paging";
import { armHeldControl } from "../../lib/arm-hand-off";
import { pressOfWrite, pressWriteOut } from "../../lib/write-press";

const pageOffset = (param: BoardPageParam): string =>
  String(typeof param === "number" ? param : param.offset);

export function useBoardCellRead(
  end: RefObject<HTMLElement | null>,
  project: string,
  filters: BoardFilters,
  cell: BoardCellAddress
) {
  const queryClient = useQueryClient();
  const query = boardPageQuery(project, filters, cell);
  const { data, fetchStatus, isFetching, isFetchingNextPage } = useInfiniteQuery(query);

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
    after: queryContinuation(queryClient, query, pageOffset, { data, fetchStatus }, (page) =>
      page?.claimWarning === undefined ? "claimed" : "unclaimed"
    ),
    reading,
  };
}
