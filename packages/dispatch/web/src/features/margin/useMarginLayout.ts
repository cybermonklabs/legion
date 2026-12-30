import { useLocation } from "react-router-dom";

import { type MarginDrawer, useMarginDrawer } from "../issue-page/margin-slot";
import { routeHasMargin, routeIsConversationTree } from "../refs/page-routes";
import { COMPACT_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { clampMarginWidth, DEFAULT_MARGIN_WIDTH } from "./margin-width";

export const MARGIN_COLUMN_CLASS = "xl:relative xl:order-3 xl:block xl:shrink-0";

export interface MarginLayout {
  columnShown: boolean;
  draws: boolean;
  drawer: MarginDrawer | undefined;
  hasMargin: boolean;
  isCompactViewport: boolean;
  railShown: boolean;
  width: number;
}

export function useMarginLayout({
  collapsed = false,
  width,
}: {
  collapsed?: boolean;
  width?: number;
}): MarginLayout {
  const isCompactViewport = useMediaQuery(COMPACT_VIEWPORT_QUERY);
  const { pathname, search } = useLocation();
  const drawer = useMarginDrawer();
  const hasMargin = routeHasMargin(pathname, search);
  const desktopMargin = drawer === undefined && !isCompactViewport && hasMargin;
  return {
    columnShown: hasMargin && !collapsed,
    draws:
      drawer !== undefined ||
      hasMargin ||
      (isCompactViewport && !routeIsConversationTree(pathname, search)),
    drawer,
    hasMargin,
    isCompactViewport,
    railShown: desktopMargin && collapsed,
    width: clampMarginWidth(width ?? DEFAULT_MARGIN_WIDTH),
  };
}
