import { type RefObject, useLayoutEffect, useState } from "react";

import { LIST_MIN_WIDTH, PANE_MIN_WIDTH } from "./useInboxLayout";

const DIVIDER_ROOM = 32;

export const SPLIT_WIDTH = LIST_MIN_WIDTH + PANE_MIN_WIDTH + DIVIDER_ROOM;

export function holdsBothPanes(width: number | undefined): boolean {
  return width === undefined || width >= SPLIT_WIDTH;
}

export function useHoldsBothPanes(box: HTMLElement | null): boolean {
  const [width, setWidth] = useState<number | undefined>(undefined);
  useLayoutEffect(() => {
    if (box === null) return;
    const measure = () => {
      if (box.clientWidth > 0) setWidth(box.clientWidth);
    };
    measure();
    if (typeof ResizeObserver !== "function") return;
    const sizes = new ResizeObserver(measure);
    sizes.observe(box);
    return () => sizes.disconnect();
  }, [box]);
  return holdsBothPanes(width);
}

export function useBoxAround(region: RefObject<HTMLElement | null>): HTMLElement | null {
  const [box, setBox] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const around = region.current?.parentElement ?? null;
    if (around !== null && around !== box) setBox(around);
  });
  return box;
}
