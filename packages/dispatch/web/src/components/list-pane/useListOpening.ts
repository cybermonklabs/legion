import type { RefObject } from "react";
import type { PaneSelection } from "./pane-selection";
import { useAnswerFocusAcrossInboxSplit, useReadingViewLanding } from "./ReadingView";
import { type InboxMode, useSearchFocusAcrossLayouts } from "./useInboxLayout";

export function useListOpening({
  bulkBarRef,
  bulkBarShown,
  columns,
  paneRef,
  paneScroller,
  paneSelection,
  phonePage,
  phoneSearching,
  searchRef,
  setPhoneSearching,
  setRowLeft,
}: {
  bulkBarRef: RefObject<HTMLElement | null>;
  bulkBarShown: boolean;
  columns: boolean;
  paneRef: RefObject<HTMLDivElement | null>;
  paneScroller: () => HTMLElement | null;
  paneSelection: PaneSelection;
  phonePage: boolean;
  phoneSearching: boolean;
  searchRef: RefObject<HTMLInputElement | null>;
  setPhoneSearching: (open: boolean) => void;
  setRowLeft: (left: boolean) => void;
}) {
  const mode: InboxMode = columns
    ? "columns"
    : !phonePage
      ? "cards"
      : paneSelection.id === undefined
        ? "list"
        : "reading";
  const phoneReading = mode === "reading";
  useAnswerFocusAcrossInboxSplit(columns, paneSelection.paneId, paneRef);
  useSearchFocusAcrossLayouts(
    phonePage,
    searchRef,
    phoneSearching,
    setPhoneSearching,
    phoneReading ? paneScroller : phonePage && bulkBarShown ? () => bulkBarRef.current : undefined
  );
  const keysOnShownRow = mode === "columns" || mode === "reading";
  /** The reader's pick of a row: beside the list it selects the row, and below that width it
   *  opens the row's reading view and takes the reader to a target in it (`ReadingView`). */
  const landOnRow = useReadingViewLanding({
    columns,
    open: (id) => {
      setRowLeft(false);
      paneSelection.open(id);
    },
    openId: paneSelection.paneId,
    viewRef: paneRef,
  });
  return { keysOnShownRow, landOnRow, mode, phoneReading };
}
