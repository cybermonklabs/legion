/** How wide the margin column may be. Its own module because the shell reads the default while
 *  `features/margin/Margin.tsx` is still loading: the margin's code is fetched after the first
 *  paint, and the width the shell restores from the reader's preference must not wait for it. */

import { useSyncExternalStore } from "react";

export const DEFAULT_MARGIN_WIDTH = 384;
export const MIN_MARGIN_WIDTH = 280;
export const MARGIN_WIDTH_STEP = 24;

/** The widest the margin may be dragged: 60 % of the viewport, never below the minimum. */
export function maxMarginWidth(viewportWidth = window.innerWidth): number {
  return Math.max(MIN_MARGIN_WIDTH, Math.floor(viewportWidth * 0.6));
}

export function clampMarginWidth(width: number, maxWidth = maxMarginWidth()): number {
  return Math.min(Math.max(width, MIN_MARGIN_WIDTH), maxWidth);
}

/** Preserve a 768 px frame where there is room for both it and the default drawer. */
export function maxDetailsWidth(clientWidth: number): number {
  return Math.min(Math.max(DEFAULT_MARGIN_WIDTH, clientWidth - 768), maxMarginWidth(clientWidth));
}

function watchClientWidth(listener: () => void) {
  // The root can change width when its scrollbar appears or disappears without a window resize.
  const observer = new ResizeObserver(listener);
  observer.observe(document.documentElement);
  window.addEventListener("resize", listener);
  return () => {
    observer.disconnect();
    window.removeEventListener("resize", listener);
  };
}

function readDetailsMaxWidth(): number {
  return maxDetailsWidth(document.documentElement.clientWidth);
}

const noSubscription = () => () => {};

/** Keep the drawer's resize limit current while it is open. */
export function useDetailsMaxWidth(open: boolean): number {
  return useSyncExternalStore(open ? watchClientWidth : noSubscription, readDetailsMaxWidth);
}

/** Resize the shell's gutter only when the clamped Details width changes. */
export function useDetailsWidth(open: boolean, width: number): number {
  return useSyncExternalStore(open ? watchClientWidth : noSubscription, () =>
    clampMarginWidth(width, readDetailsMaxWidth())
  );
}
