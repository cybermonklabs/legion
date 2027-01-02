import { clampMarginWidth, useMarginWidth } from "../margin/margin-width";
import { useMarginDrawer } from "./margin-slot";

export function useDockWidth(): { readonly width: string } | undefined {
  const open = useMarginDrawer()?.open === true;
  const [width] = useMarginWidth();
  return open ? { width: `${clampMarginWidth(width)}px` } : undefined;
}
