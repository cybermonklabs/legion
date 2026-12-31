import { type RefCallback, type RefObject, useCallback, useLayoutEffect, useRef } from "react";

import { focusLost, ownStopOf } from "../../components/focus-place";
import { abortOnReaderAct } from "../../components/reader-acts";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { ENTRY_CONTROLS } from "../shell/roving";
import { bringOnScreen } from "./identity-block";

export function controlOrRow(row: HTMLElement): HTMLElement {
  return row.querySelector<HTMLElement>(ENTRY_CONTROLS) ?? ownStopOf(row);
}

export function lastRowOf(list: HTMLElement | null): HTMLElement | null {
  const last = list?.lastElementChild;
  return last instanceof HTMLElement ? ownStopOf(last) : null;
}

function watchScroll(): () => boolean {
  const top = window.scrollY;
  const acted = abortOnReaderAct();
  const watching = new AbortController();
  let scrolled = false;
  const read = () => {
    scrolled ||= acted.signal.aborted && window.scrollY !== top;
  };
  window.addEventListener("scroll", read, { passive: true, signal: watching.signal });
  return () => {
    read();
    watching.abort();
    acted.abort();
    return scrolled;
  };
}

export function useFirstNewRow<List extends HTMLElement>(
  rows: readonly string[],
  stopOf: (row: HTMLElement) => HTMLElement,
  stays: (list: List | null) => HTMLElement | null,
  busy = false
): {
  readonly list: RefObject<List | null>;
  readonly moreLeft: RefCallback<HTMLElement>;
  readonly pressed: () => void;
} {
  const list = useRef<List>(null);
  const drawnSincePress = useRef(new Set(rows));
  const scrollWatch = useRef<(() => boolean) | undefined>(undefined);
  const scrolledSincePress = useRef(false);
  const endScrollWatch = useCallback(() => {
    const scrolled = scrollWatch.current?.() === true;
    scrollWatch.current = undefined;
    return scrolled;
  }, []);
  const handOff = useFocusHandOff(() => {
    if (!focusLost() || scrolledSincePress.current) return null;
    const firstNew = rows.findIndex((row) => !drawnSincePress.current.has(row));
    const row = list.current?.children[firstNew];
    const landing = row instanceof HTMLElement ? row : stays(list.current);
    if (landing === null) return null;
    bringOnScreen(landing);
    return landing === row ? stopOf(landing) : landing;
  });
  useLayoutEffect(() => {
    for (const row of rows) drawnSincePress.current.add(row);
    if (!busy) endScrollWatch();
  });
  const moreLeft = useCallback(
    (button: HTMLElement | null) => {
      const left = handOff(button);
      if (typeof left !== "function") return left;
      return () => {
        scrolledSincePress.current = endScrollWatch();
        left();
      };
    },
    [endScrollWatch, handOff]
  );
  const pressed = () => {
    endScrollWatch();
    scrollWatch.current = watchScroll();
    drawnSincePress.current = new Set(rows);
  };
  return { list, moreLeft, pressed };
}
