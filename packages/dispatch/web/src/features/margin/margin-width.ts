/** How wide the margin column may be. Its own module because the shell reads the default while
 *  `features/margin/Margin.tsx` is still loading: the margin's code is fetched after the first
 *  paint, and the width the shell restores from the reader's preference must not wait for it. */

import { useSyncExternalStore } from "react";

export const DEFAULT_MARGIN_WIDTH = 384;
export const MIN_MARGIN_WIDTH = 280;
export const MARGIN_WIDTH_STEP = 24;

/** The widest the margin may be dragged: 60 % of the viewport, never below the minimum. */
export function maxMarginWidth(): number {
  return Math.max(MIN_MARGIN_WIDTH, Math.floor(window.innerWidth * 0.6));
}

export function clampMarginWidth(width: number, maxWidth = maxMarginWidth()): number {
  return Math.min(Math.max(width, MIN_MARGIN_WIDTH), maxWidth);
}

/** Preserve a 768 px frame where there is room for both it and the default drawer. */
export function maxDetailsWidth(viewportWidth: number): number {
  return Math.max(
    MIN_MARGIN_WIDTH,
    Math.min(Math.max(DEFAULT_MARGIN_WIDTH, viewportWidth - 768), Math.floor(viewportWidth * 0.6))
  );
}

function watchViewport(listener: () => void) {
  window.addEventListener("resize", listener);
  return () => window.removeEventListener("resize", listener);
}

const noSubscription = () => () => {};

/** The shell and the fixed drawer use one limit, even as the window resizes. */
export function useDetailsMaxWidth(open: boolean): number {
  return useSyncExternalStore(open ? watchViewport : noSubscription, () =>
    maxDetailsWidth(window.innerWidth)
  );
}
