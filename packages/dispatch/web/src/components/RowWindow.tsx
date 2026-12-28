import { Button } from "@legion/design/ui";
import {
  defaultRangeExtractor,
  useVirtualizer,
  useWindowVirtualizer,
  type Virtualizer,
} from "@tanstack/react-virtual";
import {
  createContext,
  type FocusEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useReducer,
  useRef,
  useState,
} from "react";

import { dangerText } from "../theme/shell-classes";
import { focusLost, focusOwnStop } from "./focus-place";
import { WINDOW_OVERSCAN } from "./list/ListFrame";
import {
  type PagingEvent,
  type PagingShown,
  pagingShown,
  pagingStart,
  pagingStep,
  type QueryContinuation,
} from "./row-paging";

export const WINDOW_ROW_ATTRIBUTE = "data-window-row";

export type Continuation = QueryContinuation;

export interface Paging {
  readonly shown: PagingShown;
  readonly press: () => void;
}

export interface RowWindowOptions {
  readonly keys: readonly string[];
  readonly estimate: (index: number) => number;
  readonly gap?: number;
  readonly overscan?: number;
  readonly scroller?: RefObject<HTMLElement | null>;
  readonly after?: Continuation;
  readonly kept?: readonly string[];
  readonly enabled?: boolean;
  readonly reads?: boolean;
  readonly sharedScroll?: boolean;
}

export const MOST_KEPT_ROWS = 3;

export interface MountedRow {
  readonly index: number;
  readonly key: string;
  readonly inWindow: boolean;
  readonly spaceBefore: number;
}

export interface RowWindowModel {
  readonly listRef: (node: HTMLElement | null) => void;
  readonly mounted: readonly MountedRow[];
  readonly paddingTop: number;
  readonly paddingBottom: number;
  readonly measure: (node: Element | null) => void;
  readonly paging: Paging;
  readonly scrollToKey: (key: string) => void;
}

interface ReadersRow {
  readonly key: string;
  readonly delta: number;
}

type AnyVirtualizer = Virtualizer<Window, Element> | Virtualizer<HTMLElement, Element>;

function readersRowOf(
  virtualizer: AnyVirtualizer,
  keys: readonly string[],
  margin: number
): ReadersRow | null {
  const offset = virtualizer.scrollOffset ?? 0;
  if (offset <= margin) return null;
  const top = virtualizer.measurementsCache.find((item) => item.end > offset);
  return top === undefined ? null : { delta: top.start - offset, key: keys[top.index] ?? "" };
}

export function useRowWindow({
  after,
  enabled = true,
  estimate,
  gap = 0,
  kept,
  keys,
  overscan = WINDOW_OVERSCAN,
  reads = true,
  scroller,
  sharedScroll = false,
}: RowWindowOptions): RowWindowModel {
  const [margin, setMargin] = useState(0);
  const placed = useRef<{ keys: readonly string[]; virtualizer: AnyVirtualizer | null }>({
    keys,
    virtualizer: null,
  });
  const prior = placed.current;
  const readersRow =
    prior.keys !== keys && prior.virtualizer !== null
      ? readersRowOf(prior.virtualizer, prior.keys, margin)
      : null;
  const getItemKey = useCallback((index: number) => keys[index] ?? index, [keys]);
  const keptIndexes = (kept ?? [])
    .slice(0, MOST_KEPT_ROWS)
    .map((key) => keys.indexOf(key))
    .filter((index) => index !== -1);
  const shared = {
    count: keys.length,
    estimateSize: estimate,
    gap,
    getItemKey,
    overscan,
    rangeExtractor: (range: Parameters<typeof defaultRangeExtractor>[0]) =>
      [...new Set([...(enabled ? defaultRangeExtractor(range) : []), ...keptIndexes])].sort(
        (left, right) => left - right
      ),
    scrollMargin: margin,
  };
  const page = useWindowVirtualizer({ ...shared, enabled: scroller === undefined });
  const box = useVirtualizer({
    ...shared,
    enabled: scroller !== undefined,
    getScrollElement: () => scroller?.current ?? null,
  });
  const virtualizer = scroller === undefined ? page : box;
  const list = useRef<HTMLElement | null>(null);

  // Several columns share one window. A newly measured row above the fold in a
  // neighbouring column must not undo a scroll to the focused card.
  if (sharedScroll) virtualizer.shouldAdjustScrollPositionOnItemSizeChange = () => false;

  useLayoutEffect(() => {
    const node = list.current;
    if (node === null) return;
    const scrollBox = scroller?.current ?? null;
    const boxTop =
      scrollBox === null ? 0 : scrollBox.getBoundingClientRect().top + scrollBox.clientTop;
    const start =
      node.getBoundingClientRect().top -
      boxTop +
      (scrollBox === null ? window.scrollY : scrollBox.scrollTop);
    if (Math.abs(start - margin) >= 1) setMargin(start);
  });

  useLayoutEffect(() => {
    const before = placed.current.keys;
    placed.current = { keys, virtualizer };
    if (before === keys || readersRow === null) return;
    if (sharedScroll && !list.current?.contains(document.activeElement)) return;
    const from = before.indexOf(readersRow.key);
    const survivor = before.slice(Math.max(from, 0)).find((key) => keys.includes(key));
    if (survivor === undefined) return;
    virtualizer.getVirtualItems();
    const start = virtualizer.measurementsCache[keys.indexOf(survivor)]?.start;
    if (start === undefined) return;
    const by =
      start -
      (survivor === readersRow.key ? readersRow.delta : 0) -
      (virtualizer.scrollOffset ?? 0);
    if (Math.abs(by) < 1) return;
    const scrollBox = scroller?.current ?? null;
    if (scrollBox === null) window.scrollBy(0, by);
    else scrollBox.scrollTop += by;
  });

  const visibleEnd = virtualizer.range?.endIndex;
  const readAhead =
    enabled && reads && visibleEnd !== undefined && visibleEnd + overscan >= keys.length - 1;
  const paging = useRef(pagingStart(after?.cursor, after?.live.read().of));
  const loadedPages = useRef(0);
  const [, rerender] = useReducer((count: number) => count + 1, 0);
  const latest = useRef(after);
  latest.current = after;
  const committed = useRef<{ drawn: boolean; cursor: string | undefined; of: string | undefined }>({
    cursor: undefined,
    drawn: false,
    of: undefined,
  });
  const send = useCallback(function send(event: PagingEvent): void {
    const before = paging.current;
    const stepped = pagingStep(before, event);
    paging.current = stepped.state;
    const { id, request } = stepped;
    if (request !== undefined && id !== undefined) {
      const read = latest.current?.load;
      const of = stepped.state.of;
      if (read === undefined) {
        send({ cursor: request, id, of, outcome: "failed", type: "settled" });
      } else {
        read(request, of).then(
          (outcome) => send({ cursor: request, id, of, outcome, type: "settled" }),
          () => send({ cursor: request, id, of, outcome: "failed", type: "settled" })
        );
      }
    }
    if (pagingShown(paging.current) !== pagingShown(before)) rerender();
  }, []);
  const observe = useCallback(
    function observe(): void {
      const live = latest.current?.live.read();
      if (live === undefined) return;
      const drawn =
        committed.current.drawn &&
        committed.current.of === live.of &&
        committed.current.cursor === live.cursor;
      const seen = paging.current;
      const replaced = live.loaded < loadedPages.current;
      loadedPages.current = live.loaded;
      if (
        !replaced &&
        !seen.waiting &&
        live.of === seen.of &&
        drawn === seen.drawn &&
        live.query === seen.query &&
        live.cursor === seen.cursor
      ) {
        return;
      }
      send({
        cursor: live.cursor,
        drawn,
        of: live.of,
        query: live.query,
        replaced,
        type: "observed",
      });
    },
    [send]
  );
  const liveKey = after?.live.key;
  useEffect(() => {
    if (liveKey === undefined) return;
    return latest.current?.live.subscribe((landedPages) => {
      // A refresh can trim a page inside the very notification that appends it.
      if (landedPages !== undefined && landedPages > loadedPages.current) {
        loadedPages.current = landedPages;
      }
      queueMicrotask(observe);
    });
  }, [liveKey, observe]);
  useEffect(() => {
    if (after === undefined) return;
    const lastRow = list.current?.querySelector(`:scope > [data-index="${keys.length - 1}"]`);
    const drawn = readAhead && lastRow != null && lastRow.getBoundingClientRect().height > 0;
    committed.current = { cursor: after.cursor, drawn, of: after.population };
    observe();
  });

  const items = virtualizer.getVirtualItems();
  const range = virtualizer.range;
  const first = items[0];
  const last = items.at(-1);
  return {
    listRef: (node) => {
      list.current = node;
    },
    measure: virtualizer.measureElement,
    mounted: items.map((item, at) => {
      const before = items[at - 1];
      return {
        index: item.index,
        inWindow:
          enabled &&
          range !== null &&
          item.index >= range.startIndex - overscan &&
          item.index <= range.endIndex + overscan,
        key: keys[item.index] ?? "",
        spaceBefore: before === undefined ? 0 : Math.max(0, item.start - before.end - gap),
      };
    }),
    paging: {
      press: () => {
        const live = latest.current?.live.read();
        if (
          live === undefined ||
          committed.current.of !== live.of ||
          committed.current.cursor !== live.cursor
        ) {
          return;
        }
        observe();
        send({ type: paging.current.refused ? "retry" : "show-more" });
      },
      shown: pagingShown(paging.current),
    },
    paddingBottom: last === undefined ? 0 : virtualizer.getTotalSize() - (last.end - margin),
    paddingTop: first === undefined ? virtualizer.getTotalSize() : first.start - margin,
    scrollToKey: (key) => {
      const index = keys.indexOf(key);
      if (index === -1) return;
      const offset = virtualizer.getOffsetForIndex(index, "center");
      if (!offset) return;
      const scrollBox = scroller?.current;
      if (scrollBox) scrollBox.scrollTo({ top: offset[0] });
      else window.scrollTo({ top: offset[0] });
    },
  };
}

type HeldFocus =
  | { readonly element: Element; readonly key: string }
  | { readonly list: HTMLElement; readonly key: string };

export function useWindowFocus(
  listRef: RefObject<HTMLElement | null>,
  keys: readonly string[],
  focusSelector?: string
): {
  readonly onBlur: (event: FocusEvent<HTMLElement>) => void;
  readonly onFocus: (event: FocusEvent<HTMLElement>) => void;
} {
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
    if ("list" in noted) {
      if (!keys.includes(noted.key) || document.activeElement !== noted.list) {
        held.current = null;
        return;
      }
      const row = mountedRow(noted.key);
      if (row === null) return;
      held.current = null;
      const target =
        focusSelector === undefined ? row : row.querySelector<HTMLElement>(focusSelector);
      target?.focus({ preventScroll: true });
      return;
    }
    const list = listRef.current;
    if (noted.element.isConnected || list === null) return;
    held.current = null;
    if (!focusLost() || mountedRow(noted.key) !== null) return;
    if (noted.key === "CORE-2" || noted.key === "WIN-3") {
      console.info("FOCUS_WINDOW", JSON.stringify({ key: noted.key,
        stillLoaded: keys.includes(noted.key), list: list.getAttribute("aria-label"),
        active: document.activeElement?.getAttribute("aria-label"),
        activeTag: document.activeElement?.tagName,
      }));
    }
    focusOwnStop(list);
    // A refresh may trim the focused page. Leave a stop on the list even when there
    // is no longer a row to restore, without reclaiming focus if that page returns.
    if (document.activeElement === list && keys.includes(noted.key)) {
      held.current = { key: noted.key, list };
    }
  });

  return {
    onBlur: (event) => {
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
    onFocus: (event) => {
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
  readonly rows: readonly Row[];
  readonly rowKey: (row: Row) => string;
  readonly children: (row: Row) => ReactNode;
  readonly estimate: (row: Row) => number;
  readonly gap?: number;
  readonly scroller?: RefObject<HTMLElement | null>;
  readonly after?: Continuation;
  readonly total?: number;
  readonly label: string;
  readonly as?: "ol" | "ul";
  readonly words?: ContinuationWords;
}

export interface ContinuationWords {
  readonly more: string;
  readonly loading: string;
  readonly retry: string;
  readonly refused: string;
}

function ContinuationControl({
  paging,
  words,
}: {
  readonly paging: Paging;
  readonly words: ContinuationWords;
}): ReactNode {
  if (paging.shown === "end") return null;
  return (
    <div className="flex flex-wrap items-center justify-center gap-3">
      {paging.shown === "failed" ? (
        <p className={`text-sm ${dangerText}`} role="alert">
          {words.refused}
        </p>
      ) : null}
      <Button onClick={paging.press} pending={paging.shown === "loading"}>
        {paging.shown === "loading"
          ? words.loading
          : paging.shown === "failed"
            ? words.retry
            : words.more}
      </Button>
    </div>
  );
}

export function RowWindow<Row>({
  after,
  as: List = "ul",
  children,
  estimate,
  gap = 0,
  label,
  rowKey,
  rows,
  scroller,
  total,
  words,
}: RowWindowProps<Row>): ReactNode {
  const keySequence = useRef<readonly string[]>([]);
  const before = keySequence.current;
  if (before.length !== rows.length || rows.some((row, index) => rowKey(row) !== before[index])) {
    keySequence.current = rows.map(rowKey);
  }
  const keys = keySequence.current;
  const rowsWindow = useRowWindow({
    after,
    estimate: (index) => {
      const row = rows[index];
      return row === undefined ? 0 : estimate(row);
    },
    gap,
    keys,
    scroller,
  });
  const listRef = useRef<HTMLElement | null>(null);
  const focus = useWindowFocus(listRef, keys);
  const setSize = total ?? -1;
  return (
    <>
      <List
        aria-label={label}
        onBlur={focus.onBlur}
        onFocus={focus.onFocus}
        ref={(node: HTMLElement | null) => {
          listRef.current = node;
          rowsWindow.listRef(node);
        }}
        style={{
          display: "flex",
          flexDirection: "column",
          paddingBottom: rowsWindow.paddingBottom,
          paddingTop: rowsWindow.paddingTop,
          rowGap: gap,
        }}
        tabIndex={-1}
      >
        {rowsWindow.mounted.map(({ index, key }) => {
          const row = rows[index];
          if (row === undefined) return null;
          return (
            <WindowSlotContext
              key={key}
              value={{ index, key, measure: rowsWindow.measure, setSize }}
            >
              {children(row)}
            </WindowSlotContext>
          );
        })}
      </List>
      {after === undefined || words === undefined ? null : (
        <ContinuationControl paging={rowsWindow.paging} words={words} />
      )}
    </>
  );
}
