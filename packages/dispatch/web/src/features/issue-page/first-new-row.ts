import { type RefCallback, type RefObject, useCallback, useLayoutEffect, useRef } from "react";
import { abortOnReaderAct } from "../../components/reader-acts";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { focusLost } from "../../lib/focus-loss";
import { ownStopOf } from "../../lib/focusable";
import { ENTRY_CONTROLS } from "../../lib/roving";
import { bringOnScreen, inRoom } from "./identity-block";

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

function watchSight(control: HTMLElement): () => boolean {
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

export function useFirstNewRow<List extends HTMLElement>({
  busy = false,
  onShow,
  rows,
  stays,
  stopOf,
}: {
  readonly busy?: boolean;
  readonly onShow: () => void;
  readonly rows: readonly string[];
  readonly stays: (list: List | null) => HTMLElement | null;
  readonly stopOf: (row: HTMLElement) => HTMLElement;
}): {
  readonly control: {
    readonly busy: boolean;
    readonly onShow: () => void;
    readonly ref: RefCallback<HTMLElement>;
  };
  readonly list: RefObject<List | null>;
} {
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
    const row = list.current?.children[firstNew];
    const landing = row instanceof HTMLElement ? row : stays(list.current);
    if (landing === null) return null;
    if (pageMoves.current) bringOnScreen(landing);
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
      const endSight = watchSight(button);
      return () => {
        const inSight = endSight();
        const scrolled = endPress();
        pageMoves.current = scrolled === undefined ? inSight : !scrolled;
        left();
      };
    },
    [endPress, handOff]
  );
  const press = () => {
    endPress();
    scrolledSincePress.current = watchScroll();
    drawnSincePress.current = new Set(rows);
    pressOut.current = true;
    onShow();
  };
  return { control: { busy, onShow: press, ref }, list };
}
