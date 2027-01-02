import { type RefCallback, type RefObject, useCallback, useLayoutEffect, useRef } from "react";

const EASE_MS = 160;
const LONGEST_EASE_MS = 1_600;
const EASE_MS_PER_PX = 4;
const SHRINK_WAIT_MS = 150;

function stillness(): boolean {
  return window.matchMedia?.("(prefers-reduced-motion: reduce)").matches === true;
}

function easeMs(from: number, to: number): number {
  return Math.min(LONGEST_EASE_MS, Math.max(EASE_MS, Math.abs(to - from) * EASE_MS_PER_PX));
}

function easeTo(box: HTMLElement, height: number): void {
  if (stillness()) {
    box.style.removeProperty("transition");
  } else {
    box.style.transition = `height ${easeMs(box.getBoundingClientRect().height, height)}ms ease-out`;
  }
  box.style.height = `${height}px`;
}

function free(box: HTMLElement): void {
  box.style.removeProperty("height");
  box.style.removeProperty("overflow");
  box.style.removeProperty("transition");
}

function naturalHeight(box: HTMLElement): number {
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
}

function startGrowing(
  box: HTMLElement,
  growing: boolean,
  floor: RefObject<number>
): (() => void) | undefined {
  const inner = box.firstElementChild;
  const innerHeight = (): number => inner?.getBoundingClientRect().height ?? 0;
  if (!growing) {
    if (box.style.height !== "" && innerHeight() === 0) free(box);
    return undefined;
  }
  floor.current = box.getBoundingClientRect().height;
  box.style.overflow = "clip";
  const follow = (): void => {
    const height = innerHeight();
    if (height === 0) {
      box.style.removeProperty("height");
    } else {
      floor.current = Math.max(floor.current, height);
      easeTo(box, floor.current);
    }
  };
  follow();
  const watch = new ResizeObserver(follow);
  if (inner !== null) watch.observe(inner);
  const motion = window.matchMedia?.("(prefers-reduced-motion: reduce)");
  const stopMoving = (): void => {
    if (!stillness()) return;
    box.style.removeProperty("transition");
    box.style.height = `${Math.max(floor.current, innerHeight())}px`;
  };
  motion?.addEventListener("change", stopMoving);
  return () => {
    motion?.removeEventListener("change", stopMoving);
    watch.disconnect();
  };
}

function settle(
  box: HTMLElement,
  growing: boolean,
  filled: boolean,
  floor: number
): (() => void) | undefined {
  if (growing) {
    if (filled && box.style.height === "") box.style.height = `${floor}px`;
    return undefined;
  }
  if (box.style.height === "") return undefined;
  if (stillness()) {
    free(box);
    return undefined;
  }
  const fits = (): void => {
    if (Math.abs(naturalHeight(box) - box.getBoundingClientRect().height) <= 1) {
      box.style.removeProperty("overflow");
    } else {
      box.style.overflow = "clip";
    }
  };
  box.style.overflow = "clip";
  let pending = 0;
  const ease = (settled = false): void => {
    const to = naturalHeight(box);
    const from = box.getBoundingClientRect().height;
    if (to <= 0 || Math.abs(to - from) <= 0.5) {
      fits();
      return;
    }
    box.style.overflow = "clip";
    if (to < from && !settled) {
      window.clearTimeout(pending);
      pending = window.setTimeout(() => ease(true), SHRINK_WAIT_MS);
      return;
    }
    window.clearTimeout(pending);
    box.style.transition = "none";
    box.style.height = `${from}px`;
    box.getBoundingClientRect();
    easeTo(box, to);
    if (stillness()) fits();
  };
  box.addEventListener("transitionend", fits);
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
  const motion = window.matchMedia?.("(prefers-reduced-motion: reduce)");
  const stopMoving = (): void => {
    if (!stillness()) return;
    window.clearTimeout(pending);
    box.style.removeProperty("transition");
    const height = naturalHeight(box);
    if (height > 0) box.style.height = `${height}px`;
    fits();
  };
  motion?.addEventListener("change", stopMoving);
  return () => {
    window.clearTimeout(pending);
    box.removeEventListener("transitionend", fits);
    motion?.removeEventListener("change", stopMoving);
    drawn.disconnect();
    watch.disconnect();
  };
}

export function useGrowingBox(growing: boolean, filled: boolean): RefCallback<HTMLElement> {
  const floor = useRef(0);
  const node = useRef<HTMLElement | null>(null);
  const settledFor = useRef<{ filled: boolean; growing: boolean } | undefined>(undefined);
  const settling = useRef<(() => void) | undefined>(undefined);
  const attach = useCallback(
    (box: HTMLElement | null) => {
      if (box === null) return undefined;
      node.current = box;
      const stopGrowing = startGrowing(box, growing, floor);
      const last = settledFor.current;
      if (last?.growing === growing) {
        settling.current = settle(box, growing, last.filled, floor.current);
      }
      return () => {
        node.current = null;
        stopGrowing?.();
        settling.current?.();
        settling.current = undefined;
      };
    },
    [growing]
  );
  useLayoutEffect(() => {
    settledFor.current = { filled, growing };
    const box = node.current;
    settling.current?.();
    settling.current = box === null ? undefined : settle(box, growing, filled, floor.current);
    return () => {
      settling.current?.();
      settling.current = undefined;
    };
  }, [filled, growing]);
  return attach;
}
