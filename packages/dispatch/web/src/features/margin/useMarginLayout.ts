import { useLocation } from "react-router-dom";

import { type MarginDrawerControls, useMarginDrawerControls } from "../issue-page/margin-slot";
import { routeHasMargin } from "../refs/page-routes";
import { COMPACT_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { DEFAULT_MARGIN_WIDTH } from "./margin-width";

/** The desktop column's class: its place in the shell's row, after the page, at its own width. */
export const MARGIN_COLUMN_CLASS = "xl:relative xl:order-3 xl:block xl:shrink-0";

/** What the margin draws on this route, with its preferred width; the drawing branch clamps it. */
export interface MarginLayout {
  /** Whether the wrapper takes column width at `xl`: the route has a margin and it is not
   *  collapsed. Details takes a separate path, and CSS chooses the breakpoint. */
  columnShown: boolean;
  /** The new issue page's Details drawer, where the shell draws that page's frame; undefined on
   *  every other page, where the margin is the column it has always been. */
  drawer: MarginDrawerControls | undefined;
  hasMargin: boolean;
  isCompactViewport: boolean;
  /** Whether the margin is collapsed to its rail. Collapsed, it stays mounted under the rail,
   *  hidden: an open composer's unsent draft is still there when the margin comes back. A drawer
   *  has no rail: closed, it is gone from the screen, and Details opens it. */
  railShown: boolean;
  /** The reader's preferred width in CSS pixels, or the default. The branch that draws a width
   *  clamps it to the live viewport; the phone drawer draws no width. */
  width: number;
}

/**
 * The rule the margin draws by (`Margin.tsx`), which `MarginColumn.tsx`'s fallback holds the
 * column's place by on the frames before the margin's code arrives, so the page beside it has
 * its final width from the first paint. Its own module, as `margin-width.ts` is: the shell reads
 * it while `Margin.tsx` is still loading, so it imports nothing the shell's entry chunk does not
 * already carry.
 */
export function useMarginLayout({
  collapsed = false,
  width,
}: {
  collapsed?: boolean;
  width?: number;
}): MarginLayout {
  const isCompactViewport = useMediaQuery(COMPACT_VIEWPORT_QUERY);
  const { pathname, search } = useLocation();
  const drawer = useMarginDrawerControls();
  const hasMargin = routeHasMargin(pathname, search);
  const desktopMargin = drawer === undefined && !isCompactViewport && hasMargin;
  return {
    columnShown: hasMargin && !collapsed,
    drawer,
    hasMargin,
    isCompactViewport,
    railShown: desktopMargin && collapsed,
    width: width ?? DEFAULT_MARGIN_WIDTH,
  };
}
