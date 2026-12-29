import { type RefCallback, type RefObject, useLayoutEffect, useRef } from "react";

import { ownStopOf } from "../../components/focus-place";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { bringOnScreen } from "./identity-block";

export function linkOrRow(row: HTMLElement): HTMLElement {
  return row.querySelector<HTMLElement>("a[href]") ?? ownStopOf(row);
}

export function useFirstNewRow<List extends HTMLElement>(
  rows: number,
  stopOf: (row: HTMLElement) => HTMLElement
): { readonly list: RefObject<List | null>; readonly moreLeft: RefCallback<HTMLElement> } {
  const list = useRef<List>(null);
  const before = useRef(rows);
  const moreLeft = useFocusHandOff(() => {
    const drawn = list.current?.children;
    const row = drawn?.[Math.min(before.current, drawn.length - 1)];
    if (!(row instanceof HTMLElement)) return null;
    bringOnScreen(row);
    return stopOf(row);
  });
  useLayoutEffect(() => {
    before.current = rows;
  });
  return { list, moreLeft };
}
