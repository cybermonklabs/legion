import { useLocation } from "react-router-dom";
import { COMPACT_VIEWPORT_QUERY, useMediaQuery } from "../../hooks/useDialog";
import { useConversationHere } from "../conversation-tree/tree-here";
import { type MarginDrawer, useMarginDrawer } from "../issue-page/margin-slot";
import { routeHasMargin } from "../refs/page-routes";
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
  const treeHere = useConversationHere(pathname, search).tree && drawer === undefined;
  const hasMargin = routeHasMargin(pathname, search, treeHere);
  const desktopMargin = drawer === undefined && !isCompactViewport && hasMargin;
  return {
    columnShown: hasMargin && !collapsed,
    draws: drawer !== undefined || hasMargin || (isCompactViewport && !treeHere),
    drawer,
    hasMargin,
    isCompactViewport,
    railShown: desktopMargin && collapsed,
    width: clampMarginWidth(width ?? DEFAULT_MARGIN_WIDTH),
  };
}
