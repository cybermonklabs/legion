import { clampMarginWidth, useMarginWidth } from "../margin/margin-width";
import { useDetailsShutBeside } from "./margin-drawer-state";
import { useMarginDrawer } from "./margin-slot";

interface DockWidth {
  readonly width: string;
}

function useWidthWhile(open: boolean): DockWidth | undefined {
  const [width] = useMarginWidth();
  return open ? { width: `${clampMarginWidth(width)}px` } : undefined;
}

export function useDockWidth(): DockWidth | undefined {
  return useWidthWhile(useMarginDrawer()?.open === true);
}

export function useComingDockWidth(): DockWidth | undefined {
  const [shut] = useDetailsShutBeside();
  return useWidthWhile(!shut);
}
