import { useLayoutEffect, useRef, useState } from "react";

import { drawnHeight } from "./block-question";

const EASE_MS = 160;

/** A box around one element whose height follows that element's smoothly while growing is true.
 *  When growing begins, the box takes as its least height its own height then, or floorSource's
 *  where that is taller (the text the box's words stand in for, drawn elsewhere), so words that
 *  replace a longer text do not pull what is below up. The least height holds while the box draws
 *  something (filled); it is set in the same commit that fills the box, before the page lays the
 *  box out at its first word's height, which would clamp a scrolled pane's place. When growing
 *  ends, the box eases to its element's own height and then lets layout size it again; with a
 *  floorSource it eases to the height floorSource takes in flow and holds it until the box draws
 *  nothing, the commit in which floorSource takes its place, so nothing below moves. */
export function useGrowingBox(
  growing: boolean,
  floorSource: Element | null,
  filled: boolean
): (element: HTMLElement | null) => void {
  const [box, setBox] = useState<HTMLElement | null>(null);
  const floor = useRef(0);
  useLayoutEffect(() => {
    if (box === null) return undefined;
    const reduced = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches === true;
    const inner = box.firstElementChild;
    const innerHeight = (): number => inner?.getBoundingClientRect().height ?? 0;
    const free = (): void => {
      box.style.removeProperty("height");
      box.style.removeProperty("overflow");
      box.style.removeProperty("transition");
    };
    if (!growing) {
      if (box.style.height === "") return undefined;
      if (innerHeight() === 0) {
        free();
        return undefined;
      }
      if (floorSource !== null) {
        box.style.height = `${drawnHeight(floorSource, box.getBoundingClientRect().width)}px`;
        return undefined;
      }
      if (reduced) {
        free();
        return undefined;
      }
      box.style.height = `${innerHeight()}px`;
      const freed = window.setTimeout(free, EASE_MS + 40);
      return () => window.clearTimeout(freed);
    }
    floor.current = Math.max(
      box.getBoundingClientRect().height,
      floorSource?.getBoundingClientRect().height ?? 0
    );
    box.style.overflow = "clip";
    if (!reduced) box.style.transition = `height ${EASE_MS}ms ease-out`;
    const follow = (): void => {
      const height = innerHeight();
      if (height === 0) {
        box.style.removeProperty("height");
      } else {
        box.style.height = `${Math.max(floor.current, height)}px`;
      }
    };
    follow();
    const watch = new ResizeObserver(follow);
    if (inner !== null) watch.observe(inner);
    return () => watch.disconnect();
  }, [box, growing, floorSource]);
  useLayoutEffect(() => {
    if (box === null) return;
    if (!filled && !growing) {
      box.style.removeProperty("height");
      box.style.removeProperty("overflow");
      box.style.removeProperty("transition");
    } else if (filled && growing && box.style.height === "") {
      box.style.height = `${floor.current}px`;
    }
  }, [box, growing, filled]);
  return setBox;
}
