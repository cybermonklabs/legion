import { useLayoutEffect, useRef, useState } from "react";

import { drawnHeight } from "./block-question";

const EASE_MS = 160;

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
        if (!reduced) {
          box.style.height = `${drawnHeight(floorSource, box.getBoundingClientRect().width)}px`;
        }
        return undefined;
      }
      if (reduced) {
        free();
        return undefined;
      }
      box.style.height = `${innerHeight()}px`;
      return undefined;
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
    if (box === null) return undefined;
    if (filled) {
      if (growing && box.style.height === "") box.style.height = `${floor.current}px`;
      return undefined;
    }
    if (box.style.height === "") return undefined;
    const free = (): void => {
      box.style.removeProperty("height");
      box.style.removeProperty("overflow");
      box.style.removeProperty("transition");
    };
    const height = box.firstElementChild?.getBoundingClientRect().height ?? 0;
    if (height === 0 || window.matchMedia?.("(prefers-reduced-motion: reduce)").matches === true) {
      free();
      return undefined;
    }
    box.style.height = `${height}px`;
    const freed = window.setTimeout(free, EASE_MS + 40);
    return () => window.clearTimeout(freed);
  }, [box, growing, filled]);
  return setBox;
}
