import { useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { drawnHeight } from "./block-question";

const EASE_MS = 160;
const LONGEST_EASE_MS = 1_600;
const EASE_MS_PER_PX = 4;
const SHRINK_WAIT_MS = 150;
const LONGEST_WAIT_MS = 1_000;
const HURRY_MS = 160;
const SAME_HEIGHT_PX = 1;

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
  filled: boolean,
  onReached?: () => void
): (element: HTMLElement | null) => void {
  const [box, setBox] = useState<HTMLElement | null>(null);
  const floor = useRef(0);
  const reached = useRef(onReached);
  reached.current = onReached;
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
      if (box.style.height === "") {
        if (floorSource !== null) {
          const say = requestAnimationFrame(() => reached.current?.());
          return () => cancelAnimationFrame(say);
        }
        return undefined;
      }
      if (innerHeight() === 0) {
        free();
        if (floorSource !== null) {
          const say = requestAnimationFrame(() => reached.current?.());
          return () => cancelAnimationFrame(say);
        }
        return undefined;
      }
      if (floorSource !== null) {
        const target = (): number => drawnHeight(floorSource, box.getBoundingClientRect().width);
        const matched = (): boolean =>
          Math.abs(box.getBoundingClientRect().height - target()) <= SAME_HEIGHT_PX;
        let frame = 0;
        let capped = 0;
        let handed = false;
        const hand = (): void => {
          if (handed) return;
          handed = true;
          cancelAnimationFrame(frame);
          window.clearTimeout(capped);
          flushSync(() => reached.current?.());
        };
        const land = (): void => {
          box.style.transition = "none";
          box.style.height = `${target()}px`;
          box.getBoundingClientRect();
          hand();
        };
        const stillness = window.matchMedia?.("(prefers-reduced-motion: reduce)");
        const stopMoving = (): void => {
          if (stillness?.matches === true) land();
        };
        stillness?.addEventListener("change", stopMoving);
        if (reduced) {
          frame = requestAnimationFrame(land);
        } else {
          easeTo(box, target(), reduced);
          const watch = (): void => {
            if (matched()) hand();
            else frame = requestAnimationFrame(watch);
          };
          frame = requestAnimationFrame(watch);
          capped = window.setTimeout(() => {
            if (handed) return;
            const to = target();
            if (to <= 0) {
              cancelAnimationFrame(frame);
              box.style.removeProperty("height");
              box.style.removeProperty("overflow");
              box.style.removeProperty("transition");
              hand();
              return;
            }
            box.style.transition = `height ${HURRY_MS}ms ease-out`;
            box.style.height = `${to}px`;
          }, LONGEST_WAIT_MS);
        }
        return () => {
          handed = true;
          stillness?.removeEventListener("change", stopMoving);
          cancelAnimationFrame(frame);
          window.clearTimeout(capped);
        };
      }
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
    const stillness = window.matchMedia?.("(prefers-reduced-motion: reduce)");
    const stopMoving = (): void => {
      if (stillness?.matches !== true) return;
      box.style.transition = "none";
      box.style.height = `${floor.current}px`;
      box.getBoundingClientRect();
    };
    stillness?.addEventListener("change", stopMoving);
    return () => {
      stillness?.removeEventListener("change", stopMoving);
      watch.disconnect();
    };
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
    box.style.removeProperty("overflow");
    const naturalHeight = (): number => {
      const child = box.firstElementChild;
      if (child === null) return 0;
      const inside = window.getComputedStyle(child);
      const around = window.getComputedStyle(box);
      const edges = [
        inside.marginTop,
        inside.marginBottom,
        around.paddingTop,
        around.paddingBottom,
        around.borderTopWidth,
        around.borderBottomWidth,
      ];
      return edges.reduce(
        (height, edge) => height + (Number.parseFloat(edge) || 0),
        child.getBoundingClientRect().height
      );
    };
    let pending = 0;
    const ease = (settled = false): void => {
      const to = naturalHeight();
      const from = box.getBoundingClientRect().height;
      if (to <= 0 || Math.abs(to - from) <= 0.5) return;
      if (to < from && !settled) {
        window.clearTimeout(pending);
        pending = window.setTimeout(() => ease(true), SHRINK_WAIT_MS);
        return;
      }
      window.clearTimeout(pending);
      box.style.transition = "none";
      box.style.height = `${from}px`;
      box.getBoundingClientRect();
      easeTo(box, to, reduced);
    };
    const watch = new ResizeObserver(() => ease());
    const follow = (): void => {
      watch.disconnect();
      const child = box.firstElementChild;
      if (child !== null) watch.observe(child);
      ease();
    };
    const drawn = new MutationObserver(follow);
    drawn.observe(box, { childList: true, subtree: true });
    follow();
    const stillness = window.matchMedia?.("(prefers-reduced-motion: reduce)");
    const stop = (): void => {
      if (stillness?.matches === true) {
        window.clearTimeout(pending);
        drawn.disconnect();
        watch.disconnect();
        free();
      }
    };
    stillness?.addEventListener("change", stop);
    return () => {
      window.clearTimeout(pending);
      stillness?.removeEventListener("change", stop);
      drawn.disconnect();
      watch.disconnect();
    };
  }, [box, floorSource, growing, filled]);
  return setBox;
}
