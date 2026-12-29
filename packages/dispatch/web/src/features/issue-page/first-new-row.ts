import { type RefCallback, type RefObject, useCallback, useLayoutEffect, useRef } from "react";

import { focusLost, ownStopOf } from "../../components/focus-place";
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { bringOnScreen } from "./identity-block";

export function linkOrRow(row: HTMLElement): HTMLElement {
  return row.querySelector<HTMLElement>("a[href]") ?? ownStopOf(row);
}

export function lastRowOf(list: HTMLElement | null): HTMLElement | null {
  const last = list?.lastElementChild;
  return last instanceof HTMLElement ? ownStopOf(last) : null;
}

function watchScroll(): () => boolean {
  const top = window.scrollY;
  const acted = abortOnReaderAct();
  return () => !claimUnacted(acted) && window.scrollY !== top;
}

export function useFirstNewRow<List extends HTMLElement>(
  rows: readonly string[],
  stopOf: (row: HTMLElement) => HTMLElement,
  stays: (list: List | null) => HTMLElement | null
): { readonly list: RefObject<List | null>; readonly moreLeft: RefCallback<HTMLElement> } {
  const list = useRef<List>(null);
  const before = useRef<ReadonlySet<string>>(new Set(rows));
  const scrolledSincePress = useRef<(() => boolean) | undefined>(undefined);
  const handOff = useFocusHandOff(() => {
    if (!focusLost() || scrolledSincePress.current?.() === true) return null;
    const firstNew = rows.findIndex((row) => !before.current.has(row));
    const row = list.current?.children[firstNew];
    if (!(row instanceof HTMLElement)) return stays(list.current);
    bringOnScreen(row);
    return stopOf(row);
  });
  useLayoutEffect(() => {
    before.current = new Set(rows);
  });
  const moreLeft = useCallback(
    (button: HTMLElement | null) => {
      const left = handOff(button);
      if (button === null || typeof left !== "function") return left;
      const listening = new AbortController();
      button.addEventListener(
        "click",
        () => {
          scrolledSincePress.current?.();
          scrolledSincePress.current = watchScroll();
        },
        { signal: listening.signal }
      );
      return () => {
        listening.abort();
        left();
      };
    },
    [handOff]
  );
  return { list, moreLeft };
}
