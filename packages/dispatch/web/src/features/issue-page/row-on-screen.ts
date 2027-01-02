/** Placing a row of the issue page's outline, its plan chart and its filters on the screen.
 *  Its own module so that a reader of one row does not load the whole outline. */
import { type RefObject, useLayoutEffect, useRef } from "react";

import { moveTheScroll } from "../../lib/readers-place";
import { bringOnScreen, partToPlace, useHeldInRoom } from "./identity-block";
import { DETAILS_ATTRIBUTE } from "./margin-slot";

export function useRowOnScreen(
  row: RefObject<HTMLElement | null>,
  focused: boolean,
  below: number = BELOW_WHAT_STAYS,
  placesItself = true
): () => void {
  const seen = useHeldInRoom(row, focused);
  const pressed = useRef(false);
  const placing = useRef(placesItself);
  placing.current = placesItself;
  const press = () => {
    pressed.current = true;
    const ended = new AbortController();
    const release = () => {
      pressed.current = false;
      ended.abort();
    };
    window.addEventListener("pointerup", release, { capture: true, signal: ended.signal });
    window.addEventListener("pointercancel", release, { capture: true, signal: ended.signal });
  };
  useLayoutEffect(() => {
    const element = row.current;
    if (!focused || element === null) return;
    const place = () => {
      if (!placing.current) return;
      if (pressed.current) return;
      const part = partToPlace(element, seen.current);
      bringOnScreen(part);
      belowWhatStays(part, below);
    };
    place();
    if (typeof ResizeObserver === "undefined") return;
    const grown = new ResizeObserver(place);
    grown.observe(element);
    return () => grown.disconnect();
  }, [below, focused, row, seen]);
  return press;
}

/** The room a row keeps below what stays at the top of the page. */
export const BELOW_WHAT_STAYS = 8;

function belowWhatStays(element: HTMLElement, below: number): void {
  if (element.closest(`aside[${DETAILS_ATTRIBUTE}]`) !== null) return;
  const stays = Number.parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop);
  if (!Number.isFinite(stays)) return;
  const top = element.getBoundingClientRect().top;
  if (top < stays) moveTheScroll(element, top - stays - below);
}
