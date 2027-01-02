import { createContext, type ReactNode, type RefObject, useContext } from "react";

export interface SectionBar {
  height: number;
  top: number;
}

export interface PaneTail {
  // biome-ignore lint/plugin/free-element-prop: the pane places it under the card of whichever item it shows; DonePane draws an answered item's tail there, and DonePane imports the panes
  readonly after?: ReactNode;
}

export interface PaneScroll extends PaneTail {
  readonly content?: RefObject<HTMLDivElement | null>;
  readonly scroller?: RefObject<HTMLElement | null>;
  readonly sectionBar?: SectionBar;
}

export const PaneScrollContext = createContext<PaneScroll | null>(null);

export function usePaneScroll(): PaneScroll | null {
  return useContext(PaneScrollContext);
}

export const PANE_FILL = "flex min-h-0 flex-1 flex-col";
