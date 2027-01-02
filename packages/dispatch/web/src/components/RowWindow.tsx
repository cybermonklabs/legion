import { Button } from "@legion/design/ui";
import {
  defaultRangeExtractor,
  measureElement,
  type Range,
  useVirtualizer,
  useWindowVirtualizer,
  type Virtualizer,
} from "@tanstack/react-virtual";
import {
  type CSSProperties,
  createContext,
  type FocusEvent,
  type ReactNode,
  type RefCallback,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useInsertionEffect,
  useLayoutEffect,
  useReducer,
  useRef,
  useState,
} from "react";
import { type ButtonRead, useReadButton } from "../hooks/read-button";
import { AnchoringHold } from "../lib/native-anchoring";
import {
  moveTheBox,
  scrollportTop,
  theBrowserPulledItBack,
  whereTheReaderIs,
} from "../lib/readers-place";
import { dangerText } from "../theme/shell-classes";
import { focusLost, focusOwnStop } from "./focus-place";
import { WINDOW_OVERSCAN } from "./list/overscan";
import {
  type PagingEvent,
  type PagingShown,
  pagingHeld,
  pagingShown,
  pagingStart,
  pagingStep,
  type QueryContinuation,
} from "./row-paging";
import { WINDOW_ROW_ATTRIBUTE } from "./window-row";

export type Continuation = QueryContinuation;

export interface Paging {
  readonly shown: PagingShown;
  readonly press: () => void;
}

export interface RowHeights<Row> {
  get(row: Row): number | undefined;
  set(row: Row, height: number): unknown;
}

export interface RowWindowOptions {
  readonly keys: readonly string[];
  readonly estimate: (index: number) => number;
  readonly gap?: number;
  readonly overscan?: number;
  readonly scroller?: RefObject<HTMLElement | null>;
  readonly after?: Continuation;
  readonly kept?: readonly string[];
  readonly mounts?: boolean;
  readonly reads?: boolean;
  readonly sharedScroll?: RowHeights<number>;
}

export interface MountedRow {
  readonly index: number;
  readonly key: string;
  readonly spaceBefore: number;
  readonly spaceAfter: number;
}

export interface RowWindowModel {
  readonly listRef: (node: HTMLElement | null) => void;
  readonly mounted: readonly MountedRow[];
  readonly paddingTop: number;
  readonly paddingBottom: number;
  readonly measure: (node: Element | null) => void;
  readonly paging: Paging;
}

interface ReadersRow {
  readonly key: string;
  readonly delta: number;
}

type AnyVirtualizer = Virtualizer<Window, Element> | Virtualizer<HTMLElement, Element>;

function drawnOrKnownHeight(
  row: Element,
  entry: ResizeObserverEntry | undefined,
  virtualizer: AnyVirtualizer
): number {
  const drawn = measureElement(row, entry, virtualizer);
  if (drawn > 0) return drawn;
  const index = virtualizer.indexFromElement(row);
  const { estimateSize, getItemKey } = virtualizer.options;
  return virtualizer.itemSizeCache.get(getItemKey(index)) ?? estimateSize(index);
}

function readersRowsOf(
  virtualizer: AnyVirtualizer,
  keys: readonly string[],
  margin: number
): readonly ReadersRow[] {
  const offset = virtualizer.scrollOffset ?? 0;
  if (offset <= margin) return [];
  const screenEnd = offset + (virtualizer.scrollRect?.height ?? 0);
  return virtualizer.measurementsCache
    .filter(({ end, start }) => end > offset && start < screenEnd)
    .map(({ index, start }) => ({ delta: start - offset, key: keys[index] ?? "" }));
}

function movesOf(
  rows: readonly ReadersRow[],
  keys: readonly string[],
  virtualizer: AnyVirtualizer
): readonly number[] {
  const offset = virtualizer.scrollOffset ?? 0;
  return rows.flatMap(({ delta, key }) => {
    const start = virtualizer.measurementsCache[keys.indexOf(key)]?.start;
    return start === undefined ? [] : [start - delta - offset];
  });
}

function useAnchoringHold(scroller?: RefObject<HTMLElement | null>): () => void {
  const [anchoring] = useState(() => new AnchoringHold());
  useEffect(() => () => anchoring.release(), [anchoring]);
  return () => {
    anchoring.hold(scroller?.current ?? document.documentElement);
    anchoring.releaseAfterRendering();
  };
}

export function useRowWindow({
  after,
  estimate,
  gap = 0,
  kept = [],
  keys,
  mounts = true,
  overscan = WINDOW_OVERSCAN,
  reads = true,
  scroller,
  sharedScroll,
}: RowWindowOptions): RowWindowModel {
  const [margin, setMargin] = useState(0);
  const placed = useRef<{
    height: number;
    keys: readonly string[];
    virtualizer: AnyVirtualizer | null;
  }>({ height: 0, keys, virtualizer: null });
  const prior = placed.current;
  const readersRows =
    prior.keys !== keys && prior.virtualizer !== null
      ? readersRowsOf(prior.virtualizer, prior.keys, margin)
      : [];
  const getItemKey = useCallback((index: number) => keys[index] ?? index, [keys]);
  const keptRows = kept.map((key) => keys.indexOf(key)).filter((index) => index !== -1);
  const isUnmeasured = (index: number) =>
    sharedScroll !== undefined && sharedScroll.get(index) === undefined;
  const heightOf = (
    row: Element,
    entry: ResizeObserverEntry | undefined,
    virtualizer: AnyVirtualizer
  ): number => {
    if (sharedScroll === undefined) return drawnOrKnownHeight(row, entry, virtualizer);
    const height =
      row.getBoundingClientRect().height || drawnOrKnownHeight(row, entry, virtualizer);
    sharedScroll.set(virtualizer.indexFromElement(row), height);
    return height;
  };
  const shared = {
    count: keys.length,
    estimateSize: (index: number) => sharedScroll?.get(index) ?? estimate(index),
    gap,
    getItemKey,
    measureElement: heightOf,
    overscan,
    rangeExtractor: (range: Range) => {
      const drawn = [...(mounts ? defaultRangeExtractor(range) : []), ...keptRows];
      const unmeasuredAbove = [...keys.keys()].slice(0, Math.max(0, ...drawn)).filter(isUnmeasured);
      return [...new Set([...unmeasuredAbove, ...drawn])].sort((left, right) => left - right);
    },
    scrollMargin: margin,
  };
  const page = useWindowVirtualizer({
    ...shared,
    enabled: scroller === undefined,
    initialRect:
      kept.length === 0 ? undefined : { height: window.innerHeight, width: window.innerWidth },
  });
  const box = useVirtualizer({
    ...shared,
    enabled: scroller !== undefined,
    getScrollElement: () => scroller?.current ?? null,
  });
  const virtualizer = scroller === undefined ? page : box;
  if (sharedScroll !== undefined)
    virtualizer.shouldAdjustScrollPositionOnItemSizeChange = () => false;
  const list = useRef<HTMLElement | null>(null);

  useLayoutEffect(() => {
    const node = list.current;
    if (node === null) return;
    const scrollBox = scroller?.current ?? null;
    const start =
      node.getBoundingClientRect().top - scrollportTop(scrollBox) + whereTheReaderIs(scrollBox);
    if (Math.abs(start - margin) >= 1) setMargin(start);
  });

  const holdAnchoring = useAnchoringHold(scroller);
  const height = virtualizer.getTotalSize();
  useInsertionEffect(() => {
    if (sharedScroll !== undefined) return;
    const moves = movesOf(readersRows, keys, virtualizer);
    const apart = Math.max(...moves) - Math.min(...moves) >= 1;
    if (apart || height < placed.current.height) holdAnchoring();
  });
  useLayoutEffect(() => {
    const before = placed.current.keys;
    placed.current = { height, keys, virtualizer };
    if (sharedScroll !== undefined || before === keys) return;
    virtualizer.getVirtualItems();
    const moves = movesOf(readersRows, keys, virtualizer);
    if (moves.length === 0) return;
    const least = moves.reduce((one, other) => (Math.abs(other) < Math.abs(one) ? other : one));
    const scrollBox = scroller?.current ?? null;
    const from = virtualizer.scrollOffset ?? 0;
    const pulled = theBrowserPulledItBack(from, scrollBox) ? from - whereTheReaderIs(scrollBox) : 0;
    if (Math.abs(least + pulled) >= 1) moveTheBox(scrollBox, least + pulled);
  });

  const items = virtualizer.getVirtualItems();
  const visibleEnd = virtualizer.range?.endIndex;
  const offset = virtualizer.scrollOffset ?? 0;
  const onScreen =
    offset < margin + virtualizer.getTotalSize() &&
    offset + (virtualizer.scrollRect?.height ?? 0) > margin;
  const readAhead =
    mounts &&
    reads &&
    (sharedScroll === undefined || onScreen) &&
    visibleEnd !== undefined &&
    visibleEnd + overscan >= keys.length - 1;
  const paging = useRef(pagingStart(after?.cursor, after?.live.read().of));
  const loadedPages = useRef(0);
  const [, rerender] = useReducer((count: number) => count + 1, 0);
  const unmeasured = items.filter(({ index }) => isUnmeasured(index));
  useLayoutEffect(() => {
    let measured = false;
    for (const { index, key } of unmeasured) {
      const row = virtualizer.elementsCache.get(key);
      if (row === undefined) continue;
      virtualizer.resizeItem(index, heightOf(row, undefined, virtualizer));
      measured = true;
    }
    if (measured) rerender();
  });
  const latest = useRef(after);
  latest.current = after;
  const committed = useRef<{
    drawn: boolean;
    cursor: string | undefined;
    key: string | undefined;
    of: string | undefined;
  }>({
    cursor: undefined,
    drawn: false,
    key: undefined,
    of: undefined,
  });
  const send = useCallback(function send(event: PagingEvent, continues = false): void {
    const before = paging.current;
    const stepped = pagingStep(before, event);
    paging.current = stepped.state;
    if (!continues && pagingHeld(stepped.state)) latest.current?.hurry();
    const { id, request } = stepped;
    if (request !== undefined && id !== undefined) {
      const read = latest.current?.load;
      const of = stepped.state.of;
      if (read === undefined) {
        send({ cursor: request, id, of, outcome: "failed", type: "settled" });
      } else {
        read(request, of, continues).then(
          (outcome) => send({ cursor: request, id, of, outcome, type: "settled" }),
          () => send({ cursor: request, id, of, outcome: "failed", type: "settled" })
        );
      }
    }
    if (pagingShown(paging.current) !== pagingShown(before)) rerender();
  }, []);
  const observe = useCallback(
    function observe(continues = false): void {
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
      send(
        {
          cursor: live.cursor,
          drawn,
          of: live.of,
          query: live.query,
          replaced,
          type: "observed",
        },
        continues
      );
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
      queueMicrotask(() => observe());
    });
  }, [liveKey, observe]);
  useEffect(() => {
    if (after === undefined) return;
    const lastRow = list.current?.querySelector(`:scope > [data-index="${keys.length - 1}"]`);
    const drawn = readAhead && lastRow != null && lastRow.getBoundingClientRect().height > 0;
    const { cursor, key, of } = committed.current;
    committed.current = { cursor: after.cursor, drawn, key: after.live.key, of: after.population };
    observe(key === after.live.key && (of !== after.population || cursor !== after.cursor));
  });

  const first = items[0];
  const last = items.at(-1);
  const above = first === undefined ? virtualizer.getTotalSize() : first.start - margin;
  const below = last === undefined ? 0 : virtualizer.getTotalSize() - (last.end - margin);
  const spaceInRows = sharedScroll !== undefined && first !== undefined;
  return {
    listRef: (node) => {
      list.current = node;
    },
    measure: virtualizer.measureElement,
    mounted: items.map((item, at) => {
      const before = items[at - 1];
      return {
        index: item.index,
        key: keys[item.index] ?? "",
        spaceAfter: spaceInRows && item === last ? below : 0,
        spaceBefore:
          before !== undefined
            ? Math.max(0, item.start - before.end - gap)
            : spaceInRows
              ? above
              : 0,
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
    paddingBottom: spaceInRows ? 0 : below,
    paddingTop: spaceInRows ? 0 : above,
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

interface WindowSlot extends MountedRow {
  readonly measure: (node: Element | null) => void;
  readonly setSize: number;
}

const WindowSlotContext = createContext<WindowSlot | "aside" | undefined>(undefined);

export function useWindowRow(): {
  readonly "aria-posinset"?: number;
  readonly "aria-setsize"?: number;
  readonly "data-index"?: number;
  readonly [WINDOW_ROW_ATTRIBUTE]?: string;
  readonly hidden?: boolean;
  readonly ref?: (node: Element | null) => void;
  readonly style?: CSSProperties;
  readonly tabIndex?: number;
} {
  const slot = useContext(WindowSlotContext);
  if (slot === undefined) return {};
  if (slot === "aside") return { hidden: true };
  return {
    "aria-posinset": slot.index + 1,
    "aria-setsize": slot.setSize,
    "data-index": slot.index,
    [WINDOW_ROW_ATTRIBUTE]: slot.key,
    ref: slot.measure,
    style: {
      marginBottom: slot.spaceAfter || undefined,
      marginTop: slot.spaceBefore || undefined,
    },
    tabIndex: -1,
  };
}

export interface RowWindowProps<Row>
  extends Omit<RowWindowOptions, "estimate" | "keys" | "sharedScroll"> {
  readonly rows: readonly Row[];
  readonly aside?: readonly Row[];
  readonly rowKey: (row: Row) => string;
  readonly children: (row: Row) => ReactNode;
  readonly estimate: (row: Row) => number;
  readonly sharedScroll?: RowHeights<Row>;
  readonly total?: number;
  readonly label: string;
  readonly as?: "ol" | "ul";
  readonly className?: string;
  readonly pageButton?: PageButton;
  readonly words?: ContinuationWords;
  readonly onPagePress?: (control: HTMLButtonElement) => void;
  readonly pageControlRef?: RefCallback<HTMLElement>;
}

export interface PageButton {
  readonly read: ButtonRead;
  readonly reading: "next-page" | "refresh" | undefined;
  readonly ref: RefObject<HTMLButtonElement | null>;
  readonly words: Readonly<Record<"next-page" | "ready" | "refresh", string>>;
}

function PageButtonControl({
  button,
  paging,
}: {
  readonly button: PageButton;
  readonly paging: Paging;
}): ReactNode {
  const { read, reading, ref, words } = button;
  const more = useReadButton({
    reads: [read],
    ref,
    start: paging.press,
    words: { busy: words[reading ?? "next-page"], idle: words.ready },
  });
  if (paging.shown === "end") return null;
  return (
    <div className="mt-3 grid">
      <Button {...more.props} data-window-next={reading ?? "ready"} pending={more.out}>
        {more.label}
      </Button>
    </div>
  );
}

export interface ContinuationWords {
  readonly more: string;
  readonly loading: string;
  readonly retry: string;
  readonly refused: string;
}

function ContinuationControl({
  controlRef,
  paging,
  onPagePress,
  words,
}: {
  readonly controlRef?: RefCallback<HTMLElement>;
  readonly paging: Paging;
  readonly onPagePress?: (control: HTMLButtonElement) => void;
  readonly words: ContinuationWords;
}): ReactNode {
  if (paging.shown === "end") return null;
  const failed = paging.shown === "failed" || paging.shown === "refused";
  return (
    <div className="flex flex-wrap items-center justify-center gap-3">
      {failed ? (
        <p className={`text-sm ${dangerText}`} role="alert">
          {words.refused}
        </p>
      ) : null}
      {paging.shown === "refused" ? null : (
        <Button
          data-acts-at-once={undefined}
          onClick={(event) => {
            onPagePress?.(event.currentTarget);
            paging.press();
          }}
          pending={paging.shown === "loading"}
          ref={controlRef}
          variant={failed ? "link" : "secondary"}
        >
          {paging.shown === "loading" ? words.loading : failed ? words.retry : words.more}
        </Button>
      )}
    </div>
  );
}

export function RowWindow<Row>({
  after,
  as: List = "ul",
  aside = [],
  children,
  className,
  estimate,
  gap = 0,
  label,
  onPagePress,
  pageButton,
  pageControlRef,
  rowKey,
  rows,
  sharedScroll,
  total,
  words,
  ...windowOptions
}: RowWindowProps<Row>): ReactNode {
  const keySequence = useRef<readonly string[]>([]);
  const before = keySequence.current;
  if (before.length !== rows.length || rows.some((row, index) => rowKey(row) !== before[index])) {
    keySequence.current = rows.map(rowKey);
  }
  const keys = keySequence.current;
  const rowsWindow = useRowWindow({
    ...windowOptions,
    after,
    estimate: (index) => {
      const row = rows[index];
      return row === undefined ? 0 : estimate(row);
    },
    gap,
    keys,
    sharedScroll: sharedScroll && {
      get: (index) => {
        const row = rows[index];
        return row === undefined ? undefined : sharedScroll.get(row);
      },
      set: (index, height) => {
        const row = rows[index];
        if (row !== undefined) sharedScroll.set(row, height);
      },
    },
  });
  const listRef = useRef<HTMLElement | null>(null);
  const focus = useWindowFocus(listRef, keys);
  const setSize = total ?? -1;
  const { press, shown } = rowsWindow.paging;
  const paging: Paging = {
    press,
    // Keep the focused control until the page it will hand focus to has rendered.
    shown: shown === "end" && after?.cursor !== undefined ? "loading" : shown,
  };
  return (
    <>
      <List
        aria-label={label}
        className={className}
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
      >
        {[
          ...rowsWindow.mounted.map((mounted) => {
            const { index, key } = mounted;
            const row = rows[index];
            if (row === undefined) return null;
            return (
              <WindowSlotContext
                key={key}
                value={{ ...mounted, measure: rowsWindow.measure, setSize }}
              >
                {children(row)}
              </WindowSlotContext>
            );
          }),
          ...aside.map((row) => (
            <WindowSlotContext key={rowKey(row)} value="aside">
              {children(row)}
            </WindowSlotContext>
          )),
        ]}
      </List>
      {pageButton === undefined ? null : <PageButtonControl button={pageButton} paging={paging} />}
      {after === undefined || words === undefined ? null : (
        <ContinuationControl
          controlRef={pageControlRef}
          onPagePress={onPagePress}
          paging={paging}
          words={words}
        />
      )}
    </>
  );
}
