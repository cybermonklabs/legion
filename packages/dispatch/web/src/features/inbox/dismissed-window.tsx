import { useVirtualizer, useWindowVirtualizer, type Virtualizer } from "@tanstack/react-virtual";
import {
  createContext,
  type ReactNode,
  type RefObject,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { WINDOW_OVERSCAN } from "../../components/DataTable";
import { focusLost, focusOwnStop } from "../../components/focus-place";
import { whereTheReaderIs } from "../doc/readers-place";
import { ROW_ATTRIBUTE } from "./inbox-row";
import { type InboxListRow, rowId } from "./list-row";

/** The row's own `<li>` is measured and announces its place among all the loaded rows. */
interface WindowSlot {
  readonly count: number;
  readonly index: number;
  readonly measure: (node: Element | null) => void;
}

export const WindowSlotContext = createContext<WindowSlot | undefined>(undefined);

/** The list's `gap-3`. */
const DISMISSED_ROW_GAP = 12;

/** Estimates before the virtualizer has measured the short row or card. */
export const DISMISSED_SHORT_ROW_PX = 58;
export const DISMISSED_CARD_ROW_PX = 120;

export interface DismissedWindowHandle {
  /** Focuses a loaded row, scrolling to it first if it is not drawn yet. */
  focusRow: (id: string, index: number) => void;
}

interface DismissedWindowProps {
  /** The list column's or drawer's scroller; undefined when the page scrolls. */
  readonly box: RefObject<HTMLElement | null> | undefined;
  /** The selection beside the reading column; elsewhere the keys move focus instead. */
  readonly hand: string | undefined;
  readonly handle: RefObject<DismissedWindowHandle | null>;
  /** Undefined while rows are being adopted, a page is loading, or there is no next page. */
  readonly nextCursor: string | undefined;
  readonly onNearEnd: (() => void) | undefined;
  readonly renderRow: (row: InboxListRow) => ReactNode;
  readonly rowHeight: number;
  /** Every loaded row, including a restored row that the Inbox is still holding in place. */
  readonly rows: readonly InboxListRow[];
}

/** Both scrollers draw the same list, with at most `WINDOW_OVERSCAN` rows past either edge. */
export function DismissedWindow(props: DismissedWindowProps): ReactNode {
  return props.box === undefined ? (
    <DismissedPageWindow {...props} />
  ) : (
    <DismissedBoxWindow {...props} box={props.box} />
  );
}

function dismissedWindowOptions(props: DismissedWindowProps, margin: number) {
  return {
    count: props.rows.length,
    estimateSize: () => props.rowHeight,
    gap: DISMISSED_ROW_GAP,
    getItemKey: (index: number) => {
      const row = props.rows[index];
      return row === undefined ? index : rowId(row);
    },
    overscan: WINDOW_OVERSCAN,
    scrollMargin: margin,
  };
}

function DismissedPageWindow(props: DismissedWindowProps): ReactNode {
  const [margin, setMargin] = useState(0);
  const virtualizer = useWindowVirtualizer(dismissedWindowOptions(props, margin));
  return <DismissedRows {...props} onMargin={setMargin} virtualizer={virtualizer} />;
}

function DismissedBoxWindow(
  props: DismissedWindowProps & { readonly box: RefObject<HTMLElement | null> }
): ReactNode {
  const [margin, setMargin] = useState(0);
  const virtualizer = useVirtualizer({
    ...dismissedWindowOptions(props, margin),
    getScrollElement: () => props.box.current,
  });
  return <DismissedRows {...props} onMargin={setMargin} virtualizer={virtualizer} />;
}

function DismissedRows({
  box,
  hand,
  handle,
  nextCursor,
  onMargin,
  onNearEnd,
  renderRow,
  rows,
  virtualizer,
}: DismissedWindowProps & {
  readonly onMargin: (margin: number) => void;
  readonly virtualizer: Virtualizer<HTMLElement, Element> | Virtualizer<Window, Element>;
}): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  const pendingFocus = useRef<string | null>(null);
  const askedCursor = useRef<string | undefined>(undefined);
  const focusedIn = useRef<{ readonly element: Element; readonly id: string } | null>(null);
  const drawnRow = (id: string) =>
    list.current?.querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"]`) ?? null;

  useImperativeHandle(handle, () => ({
    focusRow: (id, index) => {
      const row = drawnRow(id);
      if (row !== null) {
        pendingFocus.current = null;
        row.focus();
        return;
      }
      pendingFocus.current = id;
      virtualizer.scrollToIndex(index, { align: "auto" });
    },
  }));

  // The header above the list can change height between commits. Measure from the scroll origin.
  useLayoutEffect(() => {
    const element = list.current;
    if (element === null) return;
    const top = element.getBoundingClientRect().top;
    const scroller = box?.current ?? null;
    // Measure from the box's border edge, not its inner scrollport.
    const scrollerTop = scroller?.getBoundingClientRect().top ?? 0;
    const start = top - scrollerTop + whereTheReaderIs(scroller);
    if (Math.abs(start - virtualizer.options.scrollMargin) >= 1) onMargin(start);
  });

  // The keyboard step already scrolled. The new row takes focus without a second scroll.
  useLayoutEffect(() => {
    const id = pendingFocus.current;
    if (id === null) return;
    const row = drawnRow(id);
    if (row === null) return;
    pendingFocus.current = null;
    row.focus({ preventScroll: true });
  });

  // The pane selection scrolls a drawn row itself. For an undrawn row, scroll here after the
  // ViewportAnchor's layout effect, which would otherwise undo the scroll.
  // biome-ignore lint/correctness/useExhaustiveDependencies: only a selection change may scroll, not a window redraw.
  useEffect(() => {
    if (hand === undefined || drawnRow(hand) !== null) return;
    const index = rows.findIndex((row) => rowId(row) === hand);
    if (index !== -1) virtualizer.scrollToIndex(index, { align: "auto" });
  }, [hand]);

  // Scrolling a focused row out of the window is not a removal of that row from the list.
  // Do not pull the reader back to it. In a modal drawer, focus the drawer itself, not the page.
  useLayoutEffect(() => {
    const noted = focusedIn.current;
    if (noted === null || noted.element.isConnected) return;
    focusedIn.current = null;
    if (!focusLost() || !rows.some((row) => rowId(row) === noted.id)) return;
    const modal = list.current?.closest<HTMLElement>('[role="dialog"][aria-modal="true"]');
    if (modal != null) focusOwnStop(modal);
  });

  const items = virtualizer.getVirtualItems();
  const first = items[0];
  const last = items.at(-1);
  const lastIndex = last?.index;
  useEffect(() => {
    if (onNearEnd === undefined || lastIndex !== rows.length - 1 || nextCursor === undefined)
      return;
    if (askedCursor.current === nextCursor) return;
    askedCursor.current = nextCursor;
    onNearEnd();
  });

  const { scrollMargin } = virtualizer.options;
  return (
    <ul
      className="flex flex-col gap-3"
      onFocus={(event) => {
        const row = event.target.closest(`[${ROW_ATTRIBUTE}]`);
        const id = row?.getAttribute(ROW_ATTRIBUTE);
        focusedIn.current = id == null ? null : { element: event.target, id };
      }}
      ref={list}
      style={{
        paddingBottom:
          last === undefined ? 0 : virtualizer.getTotalSize() - (last.end - scrollMargin),
        paddingTop: first === undefined ? 0 : first.start - scrollMargin,
      }}
    >
      {items.map((item) => {
        const row = rows[item.index];
        if (row === undefined) return null;
        return (
          <WindowSlotContext
            key={rowId(row)}
            value={{ count: rows.length, index: item.index, measure: virtualizer.measureElement }}
          >
            {renderRow(row)}
          </WindowSlotContext>
        );
      })}
    </ul>
  );
}
