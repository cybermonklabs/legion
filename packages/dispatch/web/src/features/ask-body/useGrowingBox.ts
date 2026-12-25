import { useLayoutEffect, useRef, useState } from "react";

import { drawnHeight } from "./block-question";

const EASE_MS = 160;
const LONGEST_EASE_MS = 400;
const EASE_MS_PER_PX = 6;

function easeMs(from: number, to: number): number {
  return Math.min(LONGEST_EASE_MS, Math.max(EASE_MS, Math.abs(to - from) * EASE_MS_PER_PX));
}

function easeTo(box: HTMLElement, height: number, reduced: boolean): void {
  if (!reduced) {
    box.style.transition = `height ${easeMs(box.getBoundingClientRect().height, height)}ms ease-out`;
  }
  box.style.height = `${height}px`;
}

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
          easeTo(box, drawnHeight(floorSource, box.getBoundingClientRect().width), reduced);
        }
        return undefined;
      }
      if (reduced) {
        free();
        return undefined;
      }
      easeTo(box, innerHeight(), reduced);
      return undefined;
    }
    floor.current = Math.max(
      box.getBoundingClientRect().height,
      floorSource?.getBoundingClientRect().height ?? 0
    );
    box.style.overflow = "clip";
    const follow = (): void => {
      const height = innerHeight();
      if (height === 0) {
        box.style.removeProperty("height");
      } else {
        floor.current = Math.max(floor.current, height);
        easeTo(box, floor.current, reduced);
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
    const reduced = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches === true;
    if (floorSource !== null || reduced) {
      free();
      return undefined;
    }
    const child = box.firstElementChild;
    box.style.removeProperty("overflow");
    let drawn = box.getBoundingClientRect().height;
    let eased = 0;
    const ease = (): void => {
      box.style.transition = "none";
      box.style.removeProperty("height");
      const height = box.getBoundingClientRect().height;
      const from = drawn;
      drawn = height;
      if (height <= 0 || Math.abs(height - from) <= 0.5) {
        box.style.removeProperty("transition");
        return;
      }
      window.clearTimeout(eased);
      box.style.height = `${from}px`;
      box.getBoundingClientRect();
      easeTo(box, height, reduced);
      eased = window.setTimeout(free, easeMs(from, height) + 40);
    };
    ease();
    const watch = new ResizeObserver(ease);
    if (child !== null) watch.observe(child);
    return () => {
      window.clearTimeout(eased);
      watch.disconnect();
    };
  }, [box, floorSource, growing, filled]);
  return setBox;
}
