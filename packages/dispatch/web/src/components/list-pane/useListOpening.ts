import type { RefObject } from "react";
import type { PaneSelection } from "./pane-selection";
import { useAnswerFocusAcrossInboxSplit, useReadingViewLanding } from "./ReadingView";
import type { ListRow } from "./selection-place";
import { type InboxMode, useSearchFocusAcrossLayouts } from "./useInboxLayout";

export function useListOpening<Row extends ListRow>({
  bulkBarRef,
  bulkBarShown,
  columns,
  onOpen,
  paneRef,
  paneScroller,
  paneSelection,
  phonePage,
  phoneSearching,
  searchRef,
  setPhoneSearching,
}: {
  bulkBarRef: RefObject<HTMLElement | null>;
  bulkBarShown: boolean;
  columns: boolean;
  onOpen: () => void;
  paneRef: RefObject<HTMLDivElement | null>;
  paneScroller: () => HTMLElement | null;
  paneSelection: PaneSelection<Row>;
  phonePage: boolean;
  phoneSearching: boolean;
  searchRef: RefObject<HTMLInputElement | null>;
  setPhoneSearching: (open: boolean) => void;
}) {
  const mode: InboxMode = columns
    ? "columns"
    : !phonePage
      ? "cards"
      : paneSelection.id === undefined
        ? "list"
        : "reading";
  const phoneReading = mode === "reading";
  const answerFocusBefore = useAnswerFocusAcrossInboxSplit(columns, paneSelection.paneId, paneRef);
  const searchFocusBefore = useSearchFocusAcrossLayouts(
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
      onOpen();
      paneSelection.open(id);
    },
    openId: paneSelection.paneId,
    viewRef: paneRef,
  });
  return { answerFocusBefore, keysOnShownRow, landOnRow, mode, phoneReading, searchFocusBefore };
}
