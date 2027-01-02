import { type RefCallback, type RefObject, useCallback, useLayoutEffect, useRef } from "react";

import { focusLost, inSightNow, scrollToNearest } from "../components/focus-place";
import { abortOnReaderAct } from "../components/reader-acts";
import { whereTheReaderIs } from "../lib/readers-place";
import { useFocusHandOff } from "./useFocusHandOff";

export interface RowPlace {
  readonly bringOnScreen: (element: HTMLElement) => void;
  readonly inRoom: (element: HTMLElement) => boolean;
}

export const LIST_BOX_PLACE: RowPlace = Object.freeze({
  bringOnScreen: (element: HTMLElement) => scrollToNearest(element),
  inRoom: (element: HTMLElement) => inSightNow(element, new Map()),
});

function watchScroll(scroller: HTMLElement | null): () => boolean {
  const top = whereTheReaderIs(scroller);
  const acted = abortOnReaderAct();
  const watching = new AbortController();
  let scrolled = false;
  const read = () => {
    scrolled ||= acted.signal.aborted && whereTheReaderIs(scroller) !== top;
  };
  window.addEventListener("scroll", read, {
    capture: true,
    passive: true,
    signal: watching.signal,
  });
  return () => {
    read();
    watching.abort();
    acted.abort();
    return scrolled;
  };
}

function watchSight(control: HTMLElement, inRoom: RowPlace["inRoom"]): () => boolean {
  let inSight = true;
  const read = () => {
    inSight = inRoom(control);
  };
  const observer = new IntersectionObserver(read);
  const watching = new AbortController();
  const { signal } = watching;
  const watch = () => {
    observer.observe(control);
    window.addEventListener("scroll", read, { capture: true, passive: true, signal });
  };
  control.addEventListener("focus", watch, { once: true, signal });
  return () => {
    watching.abort();
    observer.disconnect();
    return inSight;
  };
}

function childAt(list: HTMLElement | null, _id: string, index: number): Element | undefined {
  return list?.children[index];
}

function pageScroller(): HTMLElement | null {
  return null;
}

export interface FirstNewRowOptions<List extends HTMLElement> {
  readonly busy?: boolean;
  readonly onShow: () => void;
  readonly place: RowPlace;
  readonly reach?: (id: string, index: number) => boolean;
  readonly rowOf?: (list: List | null, id: string, index: number) => Element | null | undefined;
  readonly rows: readonly string[];
  readonly scroller?: () => HTMLElement | null;
  readonly stays: (list: List | null) => HTMLElement | null;
  readonly stopOf: (row: HTMLElement) => HTMLElement;
}

export interface FirstNewRow<List extends HTMLElement> {
  readonly control: {
    readonly busy: boolean;
    readonly onShow: () => void;
    readonly ref: RefCallback<HTMLElement>;
  };
  readonly list: RefObject<List | null>;
}

export function useFirstNewRowIn<List extends HTMLElement>({
  busy = false,
  onShow,
  place,
  reach,
  rowOf = childAt,
  rows,
  scroller = pageScroller,
  stays,
  stopOf,
}: FirstNewRowOptions<List>): FirstNewRow<List> {
  const list = useRef<List>(null);
  const drawnSincePress = useRef(new Set(rows));
  const scrolledSincePress = useRef<(() => boolean) | undefined>(undefined);
  const pageMoves = useRef(true);
  const pressOut = useRef(false);
  const endPress = useCallback(() => {
    const scrolled = scrolledSincePress.current?.();
    scrolledSincePress.current = undefined;
    return scrolled;
  }, []);
  const handOff = useFocusHandOff(() => {
    if (!focusLost()) return null;
    const firstNew = rows.findIndex((row) => !drawnSincePress.current.has(row));
    const newId = rows[firstNew];
    const row = newId === undefined ? undefined : rowOf(list.current, newId, firstNew);
    const moves = pageMoves.current;
    if (
      moves &&
      !(row instanceof HTMLElement) &&
      newId !== undefined &&
      reach?.(newId, firstNew) === true
    ) {
      return null;
    }
    const landing = row instanceof HTMLElement ? row : stays(list.current);
    if (landing === null) return null;
    if (moves) place.bringOnScreen(landing);
    return landing === row ? stopOf(landing) : landing;
  });
  useLayoutEffect(() => {
    const seen = drawnSincePress.current;
    let upTo = rows.length;
    if (busy && pressOut.current) {
      upTo = 0;
      rows.forEach((row, index) => {
        if (seen.has(row)) upTo = index + 1;
      });
    }
    for (const row of rows.slice(0, upTo)) seen.add(row);
    if (busy) return;
    pressOut.current = false;
    endPress();
  });
  const ref = useCallback(
    (button: HTMLElement | null) => {
      const left = handOff(button);
      if (button === null || typeof left !== "function") return left;
      const endSight = watchSight(button, place.inRoom);
      return () => {
        const inSight = endSight();
        const scrolled = endPress();
        pageMoves.current = scrolled === undefined ? inSight : !scrolled;
        left();
      };
    },
    [endPress, handOff, place.inRoom]
  );
  const press = () => {
    endPress();
    scrolledSincePress.current = watchScroll(scroller());
    drawnSincePress.current = new Set(rows);
    pressOut.current = true;
    onShow();
  };
  return { control: { busy, onShow: press, ref }, list };
}
