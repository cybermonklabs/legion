import { useWindowVirtualizer } from "@tanstack/react-virtual";
import {
  createContext,
  type FocusEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { WINDOW_OVERSCAN } from "./DataTable";
import { focusLost, focusOwnStop } from "./focus-place";

/** The attribute each mounted row carries, holding its key, by which the window finds it. */
export const WINDOW_ROW_ATTRIBUTE = "data-window-row";

/** One end of a list the server pages: another page to read, one being read, a read that failed
 *  and waits for the surface's Retry, or the end of the list. The window calls `load` when the
 *  reader's range reaches that end of the loaded rows while `state` is `"more"`. */
export interface Continuation {
  readonly state: "more" | "loading" | "failed" | "end";
  readonly load: () => void;
}

type HeldFocus =
  | { readonly element: Element; readonly key: string }
  | { readonly list: HTMLElement; readonly key: string };

function useWindowFocus(listRef: RefObject<HTMLElement | null>, keys: readonly string[]) {
  const held = useRef<HeldFocus | null>(null);
  const mountedRow = (key: string) =>
    listRef.current?.querySelector<HTMLElement>(
      `:scope > [${WINDOW_ROW_ATTRIBUTE}="${CSS.escape(key)}"]`
    ) ?? null;

  useLayoutEffect(() => {
    const leaveOnFocus = () => {
      held.current = null;
    };
    document.addEventListener("focusin", leaveOnFocus, true);
    return () => document.removeEventListener("focusin", leaveOnFocus, true);
  }, []);

  useLayoutEffect(() => {
    const noted = held.current;
    if (noted === null) return;
    if (!keys.includes(noted.key)) {
      held.current = null;
      return;
    }
    if ("list" in noted) {
      if (document.activeElement !== noted.list) {
        held.current = null;
        return;
      }
      const row = mountedRow(noted.key);
      if (row === null) return;
      held.current = null;
      row.focus({ preventScroll: true });
      return;
    }
    const list = listRef.current;
    if (noted.element.isConnected || list === null) return;
    held.current = null;
    if (!focusLost() || mountedRow(noted.key) !== null) return;
    focusOwnStop(list);
    if (document.activeElement === list) held.current = { key: noted.key, list };
  });

  return {
    onBlur: (event: FocusEvent<HTMLElement>) => {
      const noted = held.current;
      if (noted === null || !("element" in noted) || noted.element !== event.target) return;
      queueMicrotask(() => {
        if (
          held.current === noted &&
          noted.element.isConnected &&
          document.activeElement !== noted.element
        ) {
          held.current = null;
        }
      });
    },
    onFocus: (event: FocusEvent<HTMLElement>) => {
      const row = event.target.closest(`[${WINDOW_ROW_ATTRIBUTE}]`);
      const key =
        row?.parentElement === listRef.current ? row?.getAttribute(WINDOW_ROW_ATTRIBUTE) : null;
      held.current = key == null ? null : { element: event.target, key };
    },
  };
}

interface WindowSlot {
  readonly index: number;
  readonly key: string;
  readonly measure: (node: Element | null) => void;
  readonly setSize: number;
}

const WindowSlotContext = createContext<WindowSlot | undefined>(undefined);

/** The props a row of a `RowWindow` spreads on its own element: its place in the whole list for a
 *  screen reader, its key, the measure of its height, and a focus out of the tab order, which the
 *  list gives back to it when it returns to the window. Outside a window it gives none. */
export function useWindowRow(): {
  readonly "aria-posinset"?: number;
  readonly "aria-setsize"?: number;
  readonly "data-index"?: number;
  readonly [WINDOW_ROW_ATTRIBUTE]?: string;
  readonly ref?: (node: Element | null) => void;
  readonly tabIndex?: number;
} {
  const slot = useContext(WindowSlotContext);
  if (slot === undefined) return {};
  return {
    "aria-posinset": slot.index + 1,
    "aria-setsize": slot.setSize,
    "data-index": slot.index,
    [WINDOW_ROW_ATTRIBUTE]: slot.key,
    ref: slot.measure,
    tabIndex: -1,
  };
}

export interface RowWindowProps<Row> {
  /** Every loaded row, in the order the list draws them. */
  readonly rows: readonly Row[];
  readonly rowKey: (row: Row) => string;
  /** A row, which spreads `useWindowRow()` on its own element. */
  readonly renderRow: (row: Row) => ReactNode;
  /** The height in px a row is taken to have until it is mounted and measured. */
  readonly estimate: (row: Row) => number;
  /** The gap in px between two rows. */
  readonly gap?: number;
  /** The rows after the last loaded one. */
  readonly after?: Continuation;
  /** How many rows the whole list holds, where the server says; without it a screen reader
   *  hears that the size is unknown. */
  readonly total?: number;
  readonly label: string;
  readonly as?: "ol" | "ul";
}

/**
 * A list of the server's records, in a page that scrolls, that mounts one window of them: the
 * rows that meet the screen and `WINDOW_OVERSCAN` rows beyond each edge, in a box as tall as
 * every loaded row. A focused row that leaves the window hands the focus to the list, not to the
 * page's body, and takes it back once it is mounted again while the list still holds it.
 */
export function RowWindow<Row>({
  after,
  as: List = "ul",
  estimate,
  gap = 0,
  label,
  renderRow,
  rowKey,
  rows,
  total,
}: RowWindowProps<Row>): ReactNode {
  const keySequence = useRef<readonly string[]>([]);
  const before = keySequence.current;
  if (before.length !== rows.length || rows.some((row, index) => rowKey(row) !== before[index])) {
    keySequence.current = rows.map(rowKey);
  }
  const keys = keySequence.current;
  const [margin, setMargin] = useState(0);
  const getItemKey = useCallback((index: number) => keys[index] ?? index, [keys]);
  const virtualizer = useWindowVirtualizer({
    count: rows.length,
    estimateSize: (index) => {
      const row = rows[index];
      return row === undefined ? 0 : estimate(row);
    },
    gap,
    getItemKey,
    overscan: WINDOW_OVERSCAN,
    scrollMargin: margin,
  });
  const listRef = useRef<HTMLElement | null>(null);
  const focus = useWindowFocus(listRef, keys);

  useLayoutEffect(() => {
    const list = listRef.current;
    if (list === null) return;
    const start = list.getBoundingClientRect().top + window.scrollY;
    if (Math.abs(start - virtualizer.options.scrollMargin) >= 1) setMargin(start);
  });

  const items = virtualizer.getVirtualItems();
  const first = items[0];
  const last = items.at(-1);
  const reachesEnd = last !== undefined && last.index === rows.length - 1;
  const askedAt = useRef<number | undefined>(undefined);
  useEffect(() => {
    if (!reachesEnd || after?.state !== "more" || askedAt.current === rows.length) return;
    askedAt.current = rows.length;
    after.load();
  });

  const setSize = total ?? -1;
  return (
    <List
      aria-label={label}
      onBlur={focus.onBlur}
      onFocus={focus.onFocus}
      ref={(node: HTMLElement | null) => {
        listRef.current = node;
      }}
      style={{
        display: "flex",
        flexDirection: "column",
        paddingBottom: last === undefined ? 0 : virtualizer.getTotalSize() - (last.end - margin),
        paddingTop: first === undefined ? 0 : first.start - margin,
        rowGap: gap,
      }}
      tabIndex={-1}
    >
      {items.map((item) => {
        const row = rows[item.index];
        const key = keys[item.index];
        if (row === undefined || key === undefined) return null;
        return (
          <WindowSlotContext
            key={key}
            value={{ index: item.index, key, measure: virtualizer.measureElement, setSize }}
          >
            {renderRow(row)}
          </WindowSlotContext>
        );
      })}
    </List>
  );
}
