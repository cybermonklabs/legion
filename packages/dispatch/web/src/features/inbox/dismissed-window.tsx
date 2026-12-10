import {
  measureElement,
  useVirtualizer,
  useWindowVirtualizer,
  type Virtualizer,
} from "@tanstack/react-virtual";
import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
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

/** Estimate before the virtualizer measures a compact row. */
export const DISMISSED_SHORT_ROW_PX = 56;

export interface DismissedWindowHandle {
  /** Draws a loaded row, scrolling to it first if it is not drawn yet, and hands the drawn row to
   *  `land` in the commit that draws it, for the selection bar's hand-off (`MarkedList`'s
   *  `drawRow`). No move of the focus takes the landing back meanwhile: the hand-off owes it, and
   *  takes it back itself with what this answers, which does nothing once the row is handed over.
   *  A row the loaded rows lose before it is drawn is never handed over. */
  drawRow: (id: string, index: number, land: (row: HTMLElement) => void) => () => void;
  /** Focuses a loaded row, scrolling to it first if needed. A range step extends only once its
   *  destination takes focus; a cancelled request never calls `onFocus`. */
  focusRow: (id: string, index: number, align?: "auto" | "center", onFocus?: () => void) => void;
  /** The loaded destination of the still-owned focus request, if any. */
  focusTarget: () => string | undefined;
  /** Retargets a still-owned request without changing its origin or creating a new request. */
  carryFocus: (id: string, index: number) => void;
  /** The still-loaded row whose focus fell to the page or drawer when the window passed it. */
  windowedOrigin: () => string | undefined;
}

type RowFocus =
  | { readonly element: Element; readonly id: string }
  | { readonly fallback: HTMLElement | null; readonly id: string };

interface PendingFocus {
  readonly id: string;
  readonly origin: Element | null;
  readonly originId: string | undefined;
  readonly onFocus: (() => void) | undefined;
}

interface DismissedWindowProps {
  /** The list column's or drawer's scroller; undefined when the page scrolls. */
  readonly box: RefObject<HTMLElement | null> | undefined;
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

/** TanStack's own measure of a row that has a box. The Inbox keeps its list mounted under a
 *  hidden ancestor while a reading view is open in its place, and a row there has no box (no
 *  client rect): the zero size the browser reports for it is no measurement, so the row keeps its
 *  last measured size, else its estimate, until the browser lays it out again. A drawn row of
 *  zero height still has a box, and is measured as usual. */
function measureRow(
  element: Element,
  entry: ResizeObserverEntry | undefined,
  instance: Virtualizer<HTMLElement, Element> | Virtualizer<Window, Element>
): number {
  if (element.getClientRects().length > 0) return measureElement(element, entry, instance);
  const index = instance.indexFromElement(element);
  return (
    instance.itemSizeCache.get(instance.options.getItemKey(index)) ??
    instance.options.estimateSize(index)
  );
}

function useDismissedWindowOptions({ rowHeight, rows }: DismissedWindowProps, margin: number) {
  // TanStack remeasures the loaded list when the callback changes. Keep immutable key snapshots
  // while the ordered IDs match, so old callbacks keep the sequence they captured.
  const keySequence = useRef<readonly string[]>([]);
  const before = keySequence.current;
  if (before.length !== rows.length || rows.some((row, index) => rowId(row) !== before[index])) {
    keySequence.current = rows.map(rowId);
  }
  const keys = keySequence.current;
  const getItemKey = useCallback((index: number) => keys[index] ?? index, [keys]);
  return {
    count: rows.length,
    estimateSize: () => rowHeight,
    gap: 0,
    getItemKey,
    measureElement: measureRow,
    // Keep the established edge-row allowance within WINDOW_OVERSCAN.
    overscan: WINDOW_OVERSCAN - 1,
    scrollMargin: margin,
  };
}

function DismissedPageWindow(props: DismissedWindowProps): ReactNode {
  const [margin, setMargin] = useState(0);
  const options = useDismissedWindowOptions(props, margin);
  const virtualizer = useWindowVirtualizer(options);
  return <DismissedRows {...props} onMargin={setMargin} virtualizer={virtualizer} />;
}

function DismissedBoxWindow(
  props: DismissedWindowProps & { readonly box: RefObject<HTMLElement | null> }
): ReactNode {
  const [margin, setMargin] = useState(0);
  const options = useDismissedWindowOptions(props, margin);
  const virtualizer = useVirtualizer({
    ...options,
    getScrollElement: () => props.box.current,
  });
  return <DismissedRows {...props} onMargin={setMargin} virtualizer={virtualizer} />;
}

function DismissedRows({
  box,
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
  const pendingFocus = useRef<PendingFocus | null>(null);
  // The selection bar's landing on a row the window has not drawn (`drawRow`), until the commit
  // that draws the row hands it over.
  const pendingLanding = useRef<{
    readonly id: string;
    readonly land: (row: HTMLElement) => void;
  } | null>(null);
  const askedCursor = useRef<string | undefined>(undefined);
  const focusedIn = useRef<RowFocus | null>(null);
  const drawnRow = (id: string) =>
    list.current?.querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"]`) ?? null;
  // A windowed-out row may lose focus to the body, but a blurred drawn control or a removed
  // origin no longer owns the request. Every reader uses this same ownership and loaded check.
  const ownsFocus = ({ id, origin, originId }: PendingFocus): boolean =>
    rows.some((row) => rowId(row) === id) &&
    ((origin?.isConnected !== false && document.activeElement === origin) ||
      (origin?.isConnected === false &&
        originId !== undefined &&
        focusLost() &&
        drawnRow(originId) === null &&
        rows.some((row) => rowId(row) === originId)));

  useImperativeHandle(handle, () => ({
    drawRow: (id, index, land) => {
      const row = drawnRow(id);
      if (row !== null) {
        pendingLanding.current = null;
        land(row);
        return () => undefined;
      }
      const pending = { id, land };
      pendingLanding.current = pending;
      virtualizer.scrollToIndex(index, { align: "auto" });
      return () => {
        if (pendingLanding.current !== pending) return;
        pendingLanding.current = null;
        virtualizer.cancelScroll();
      };
    },
    focusRow: (id, index, align = "auto", onFocus) => {
      const row = drawnRow(id);
      if (row !== null) {
        pendingFocus.current = null;
        row.focus();
        onFocus?.();
        return;
      }
      const origin = document.activeElement;
      const fromRow = origin?.closest(`[${ROW_ATTRIBUTE}]`);
      const originId =
        fromRow != null && list.current?.contains(fromRow)
          ? (fromRow.getAttribute(ROW_ATTRIBUTE) ?? undefined)
          : undefined;
      pendingFocus.current = { id, onFocus, origin, originId };
      virtualizer.scrollToIndex(index, { align });
    },
    focusTarget: () => {
      const pending = pendingFocus.current;
      return pending !== null && ownsFocus(pending) ? pending.id : undefined;
    },
    carryFocus: (id, index) => {
      const pending = pendingFocus.current;
      if (pending === null || !ownsFocus(pending)) return;
      const row = drawnRow(id);
      if (row !== null) {
        // Focusing the already-focused origin need not emit focusin to cancel the old target.
        pendingFocus.current = null;
        row.focus({ preventScroll: true });
        return;
      }
      pendingFocus.current = { ...pending, id, onFocus: undefined };
      virtualizer.scrollToIndex(index, { align: "auto" });
    },
    windowedOrigin: () => {
      const noted = focusedIn.current;
      if (noted === null || !("fallback" in noted)) return undefined;
      const atFallback =
        noted.fallback === null ? focusLost() : document.activeElement === noted.fallback;
      return atFallback ? noted.id : undefined;
    },
  }));

  // The header above the list can change height between commits. Measure from the scroll origin.
  // A list under a hidden ancestor has no box, and its zero rect is no new margin: the last one
  // measured stands until the list is laid out again.
  useLayoutEffect(() => {
    const element = list.current;
    if (element === null || element.getClientRects().length === 0) return;
    const top = element.getBoundingClientRect().top;
    const scroller = box?.current ?? null;
    // Measure from the box's border edge, not its inner scrollport.
    const scrollerTop = scroller?.getBoundingClientRect().top ?? 0;
    const start = top - scrollerTop + whereTheReaderIs(scroller);
    if (Math.abs(start - virtualizer.options.scrollMargin) >= 1) onMargin(start);
  });

  // A real move spends both the pending request and the noted row, even if the new control
  // blurs before the next redraw. The list's onFocus records the new row, if any.
  useLayoutEffect(() => {
    const cancelOnFocus = (event: FocusEvent) => {
      const pending = pendingFocus.current;
      if (pending !== null && event.target !== pending.origin) pendingFocus.current = null;
      focusedIn.current = null;
    };
    document.addEventListener("focusin", cancelOnFocus, true);
    return () => document.removeEventListener("focusin", cancelOnFocus, true);
  }, []);

  // The press already scrolled. Allow focus to fall to the body if the window moved past its
  // origin, but not if the reader blurred a still-drawn control or that origin row was removed.
  useLayoutEffect(() => {
    const pending = pendingFocus.current;
    if (pending === null) return;
    if (!ownsFocus(pending)) {
      pendingFocus.current = null;
      return;
    }
    const row = drawnRow(pending.id);
    if (row === null) return;
    pendingFocus.current = null;
    row.focus({ preventScroll: true });
    pending.onFocus?.();
  });

  // The bar's landing (`drawRow`) is the hand-off's to take back, so no focus move spends it: it
  // is handed over in the commit that draws its row, or dropped once the loaded rows lose it. The
  // index scroll only drew the row; its measured mark takes over from there, so the scroll stops
  // retargeting the box.
  useLayoutEffect(() => {
    const pending = pendingLanding.current;
    if (pending === null) return;
    if (!rows.some((row) => rowId(row) === pending.id)) {
      pendingLanding.current = null;
      return;
    }
    const row = drawnRow(pending.id);
    if (row === null) return;
    pendingLanding.current = null;
    virtualizer.cancelScroll();
    pending.land(row);
  });

  useLayoutEffect(() => {
    const noted = focusedIn.current;
    if (noted !== null && "fallback" in noted && !rows.some((row) => rowId(row) === noted.id)) {
      focusedIn.current = null;
    }
  }, [rows]);

  // Scrolling a focused row out of the window is not a removal of that row from the list.
  // Do not pull the reader back to it. In a modal drawer, focus the drawer itself, not the page.
  useLayoutEffect(() => {
    const noted = focusedIn.current;
    if (
      noted === null ||
      "fallback" in noted ||
      noted.element.isConnected ||
      pendingFocus.current !== null
    ) {
      return;
    }
    focusedIn.current = null;
    if (!focusLost() || drawnRow(noted.id) !== null || !rows.some((row) => rowId(row) === noted.id))
      return;
    const modal = list.current?.closest<HTMLElement>('[role="dialog"][aria-modal="true"]') ?? null;
    if (modal !== null) focusOwnStop(modal);
    // Record the fallback after focusOwnStop's synchronous focusin. A later focusin spends it.
    if (modal === null || document.activeElement === modal) {
      focusedIn.current = { fallback: modal, id: noted.id };
    }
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
    // The window places its own rows: the spacers above and below them stand for the rows it does
    // not draw. So the browser's scroll anchoring takes no part in it (`[overflow-anchor:none]`,
    // the sidebar's precedent in `app.tsx`): a commit that swaps the rows it draws would
    // otherwise move the scroller by itself, as it moved the drawer's from 1200 to 1032 px when
    // the focus fell back to the drawer (`inbox-dismissed-window.e2e.ts`).
    <ul
      className="flex flex-col [overflow-anchor:none]"
      onBlur={(event) => {
        const noted = focusedIn.current;
        if (noted === null || !("element" in noted) || noted.element !== event.target) return;
        // On removal, blur can fire before the node disconnects. An ordinary blur leaves it
        // connected, but a tab or window blur leaves it as activeElement.
        queueMicrotask(() => {
          if (
            focusedIn.current === noted &&
            noted.element.isConnected &&
            document.activeElement !== noted.element
          ) {
            focusedIn.current = null;
          }
        });
      }}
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
