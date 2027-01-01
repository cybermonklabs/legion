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
import { type ButtonRead, readOut } from "../../components/read-button";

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
  const { data, error, fetchStatus, isFetchingNextPage } = useInfiniteQuery(query);
  const read: ButtonRead = { error, fetchStatus };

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
    : readOut(read)
      ? "refresh"
      : undefined;
  return {
    after: queryContinuation(queryClient, query, pageOffset, { data, fetchStatus }, (page) =>
      page?.claimWarning === undefined ? "claimed" : "unclaimed"
    ),
    read,
    reading,
  };
}
