import { createContext, type ReactNode, type RefObject, useContext } from "react";

export interface SectionBar {
  height: number;
  top: number;
}

export interface PaneScroll {
  // biome-ignore lint/plugin/free-element-prop: hands PaneFrame's after, main's trailing content of the pane, to the card column below the card
  readonly after?: ReactNode;
  readonly content?: RefObject<HTMLDivElement | null>;
  readonly scroller?: RefObject<HTMLElement | null>;
  readonly sectionBar?: SectionBar;
}

export const PaneScrollContext = createContext<PaneScroll | null>(null);

export function usePaneScroll(): PaneScroll | null {
  return useContext(PaneScrollContext);
}

export const PANE_FILL = "flex min-h-0 flex-1 flex-col";
