import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { focusLost, focusOwnStop } from "../../components/focus-place";
import {
  type RowWindow,
  useBoxWindow,
  usePageWindow,
  WindowSlotContext,
} from "../../components/list/ListFrame";
import { WINDOW_OVERSCAN } from "../../components/list/overscan";
import type { RowWindow as ListRowWindow } from "../../components/list-pane/list-types";
import { READER_ACTS } from "../../components/reader-acts";
import { whereTheReaderIs } from "../../lib/readers-place";
import { movesTheReader, whichWayTheKeyScrolls } from "../../lib/readers-scroll";
import { ROW_ATTRIBUTE } from "./inbox-row";
import { type InboxListRow, rowId } from "./list-row";

const DISMISSED_ROW_GAP = 12;

export const DISMISSED_SHORT_ROW_PX = 58;
export const DISMISSED_CARD_ROW_PX = 120;

export type DismissedWindowHandle = ListRowWindow;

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
  readonly box: RefObject<HTMLElement | null> | undefined;
  readonly children: (row: InboxListRow) => ReactNode;
  readonly hidden: boolean;
  readonly handle: RefObject<DismissedWindowHandle | null>;
  readonly nextCursor: string | undefined;
  readonly onNearEnd: (() => void) | undefined;
  readonly rowHeight: number;
  readonly rows: readonly InboxListRow[];
}

export function DismissedWindow(props: DismissedWindowProps): ReactNode {
  return props.box === undefined ? (
    <DismissedPageWindow {...props} />
  ) : (
    <DismissedBoxWindow {...props} box={props.box} />
  );
}

function useDismissedWindowOptions(
  { hidden, rowHeight, rows }: DismissedWindowProps,
  margin: number
) {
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
    gap: DISMISSED_ROW_GAP,
    getItemKey,
    overscan: WINDOW_OVERSCAN - 1,
    scrollMargin: margin,
    useCachedMeasurements: hidden,
  };
}

function DismissedPageWindow(props: DismissedWindowProps): ReactNode {
  const [margin, setMargin] = useState(0);
  const options = useDismissedWindowOptions(props, margin);
  const virtualizer = usePageWindow(options);
  return <DismissedRows {...props} onMargin={setMargin} virtualizer={virtualizer} />;
}

function DismissedBoxWindow(
  props: DismissedWindowProps & { readonly box: RefObject<HTMLElement | null> }
): ReactNode {
  const [margin, setMargin] = useState(0);
  const options = useDismissedWindowOptions(props, margin);
  const virtualizer = useBoxWindow({ ...options, scroller: props.box });
  return <DismissedRows {...props} onMargin={setMargin} virtualizer={virtualizer} />;
}

function roomForTheKey(box: HTMLElement, key: KeyboardEvent): boolean {
  const way = whichWayTheKeyScrolls(key);
  if (way === "up") return box.scrollTop >= 1;
  return way === "down" && box.scrollHeight - box.clientHeight - box.scrollTop >= 1;
}

function DismissedRows({
  box,
  children,
  handle,
  hidden,
  nextCursor,
  onMargin,
  onNearEnd,
  rows,
  virtualizer,
}: DismissedWindowProps & {
  readonly onMargin: (margin: number) => void;
  readonly virtualizer: RowWindow;
}): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  const pendingFocus = useRef<PendingFocus | null>(null);
  const pendingLanding = useRef<{
    readonly id: string;
    readonly land: (row: HTMLElement) => void;
  } | null>(null);
  const askedCursor = useRef<string | undefined>(undefined);
  const focusedIn = useRef<RowFocus | null>(null);
  const keyedScroll = useRef<KeyboardEvent | null>(null);
  const drawnRow = (id: string) =>
    list.current?.querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"]`) ?? null;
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

  useLayoutEffect(() => {
    if (hidden) return;
    const element = list.current;
    if (element === null) return;
    const top = element.getBoundingClientRect().top;
    const scroller = box?.current ?? null;
    const scrollerTop = scroller?.getBoundingClientRect().top ?? 0;
    const start = top - scrollerTop + whereTheReaderIs(scroller);
    if (Math.abs(start - virtualizer.options.scrollMargin) >= 1) onMargin(start);
  });

  useLayoutEffect(() => {
    const cancelOnFocus = (event: FocusEvent) => {
      const pending = pendingFocus.current;
      if (pending !== null && event.target !== pending.origin) pendingFocus.current = null;
      focusedIn.current = null;
    };
    document.addEventListener("focusin", cancelOnFocus, true);
    return () => document.removeEventListener("focusin", cancelOnFocus, true);
  }, []);

  useLayoutEffect(() => {
    const ended = new AbortController();
    const note = (event: Event) => {
      const scroller = box?.current ?? null;
      keyedScroll.current =
        event instanceof KeyboardEvent &&
        movesTheReader(event) &&
        scroller !== null &&
        event.target instanceof Node &&
        list.current?.contains(event.target) === true &&
        roomForTheKey(scroller, event)
          ? event
          : null;
    };
    for (const type of READER_ACTS) {
      document.addEventListener(type, note, { capture: true, passive: true, signal: ended.signal });
    }
    document.addEventListener(
      "scrollend",
      (event) => {
        if (event.target === box?.current) keyedScroll.current = null;
      },
      { capture: true, passive: true, signal: ended.signal }
    );
    return () => ended.abort();
  }, [box]);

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
    const key = keyedScroll.current;
    const keyScrolls = key !== null && key.eventPhase === Event.NONE && !key.defaultPrevented;
    const stop =
      list.current?.closest<HTMLElement>('[role="dialog"][aria-modal="true"]') ??
      (keyScrolls ? (box?.current ?? null) : null);
    if (stop !== null) focusOwnStop(stop);
    if (stop === null || document.activeElement === stop) {
      focusedIn.current = { fallback: stop, id: noted.id };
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
    <ul
      className="flex flex-col gap-3"
      onBlur={(event) => {
        const noted = focusedIn.current;
        if (noted === null || !("element" in noted) || noted.element !== event.target) return;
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
            {children(row)}
          </WindowSlotContext>
        );
      })}
    </ul>
  );
}
