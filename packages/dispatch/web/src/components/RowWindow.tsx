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
import { WINDOW_OVERSCAN } from "./DataTable";
import { focusLost, focusOwnStop } from "./focus-place";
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
    return latest.current?.live.subscribe(() => queueMicrotask(observe));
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
      if (index !== -1) virtualizer.scrollToIndex(index, { align: "auto" });
    },
  };
}

type HeldFocus =
  | { readonly element: Element; readonly key: string }
  | { readonly list: HTMLElement; readonly key: string };

export function useWindowFocus(
  listRef: RefObject<HTMLElement | null>,
  keys: readonly string[]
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
    const say = (decided: string, facts: Record<string, unknown> = {}) => {
      const kept = globalThis as unknown as { boardTrace?: unknown[] };
      kept.boardTrace ??= [];
      kept.boardTrace.push({
        at: Math.round(performance.now()),
        decided,
        focus: (document.activeElement as HTMLElement | null)?.tagName.toLowerCase() ?? "nothing",
        key: noted?.key ?? "none",
        kind: noted === null ? "none" : "list" in noted ? "list" : "row",
        step: "window.focus",
        ...facts,
      });
    };
    if (noted === null) return;
    if (!keys.includes(noted.key)) {
      say("the key left this list, so the hold is dropped");
      held.current = null;
      return;
    }
    if ("list" in noted) {
      if (document.activeElement !== noted.list) {
        say("the focus is no longer on the list it was handed to");
        held.current = null;
        return;
      }
      const row = mountedRow(noted.key);
      if (row === null) {
        say("the row is still not drawn, so the hold waits");
        return;
      }
      say("the row is drawn, so it takes the focus back");
      held.current = null;
      row.focus({ preventScroll: true });
      return;
    }
    const list = listRef.current;
    if (noted.element.isConnected || list === null) return;
    held.current = null;
    if (!focusLost() || mountedRow(noted.key) !== null) {
      say("the row left but the focus is elsewhere, so nothing is taken", {
        lost: focusLost(),
        mounted: mountedRow(noted.key) !== null,
      });
      return;
    }
    focusOwnStop(list);
    say("the row left and the focus was lost, so the list takes it");
    if (document.activeElement === list) held.current = { key: noted.key, list };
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
