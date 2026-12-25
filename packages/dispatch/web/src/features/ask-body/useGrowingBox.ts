import { useLayoutEffect, useRef, useState } from "react";

import { drawnHeight } from "./block-question";

const EASE_MS = 160;

/** A box around one element whose height follows that element's smoothly while growing is true.
 *  When growing begins, the box takes as its least height its own height then, or floorSource's
 *  where that is taller (the text the box's words stand in for, drawn elsewhere), so words that
 *  replace a longer text do not pull what is below up. The least height holds while the box draws
 *  something (filled); it is set in the same commit that fills the box, before the page lays the
 *  box out at its first word's height, which would clamp a scrolled pane's place. When growing
 *  ends, the box eases to the height floorSource now takes, else its element's own, and then lets
 *  layout size it again, so floorSource can take its place with nothing below moving. */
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
    if (!growing) {
      if (box.style.height === "") return undefined;
      const free = (): void => {
        box.style.removeProperty("height");
        box.style.removeProperty("overflow");
        box.style.removeProperty("transition");
      };
      if (reduced || innerHeight() === 0) {
        free();
        return undefined;
      }
      const end =
        floorSource === null
          ? innerHeight()
          : drawnHeight(floorSource, box.getBoundingClientRect().width);
      box.style.height = `${end}px`;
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
    if (box !== null && growing && filled && box.style.height === "") {
      box.style.height = `${floor.current}px`;
    }
  }, [box, growing, filled]);
  return setBox;
}
