import { useSyncExternalStore } from "react";

import { useMediaQuery } from "../../../hooks/useDialog";
import { panelState, subscribePanel } from "./panel-store";

export const PANEL_COVERS_QUERY = "(width < 56rem)";

export const PANEL_AT_SIDE =
  "fixed inset-0 min-[56rem]:left-auto min-[56rem]:w-[420px] xl:sticky xl:top-0 xl:z-auto xl:h-dvh xl:shrink-0 xl:order-3";

export const SHELL_BESIDE_PANEL = "min-[56rem]:pr-[420px] xl:pr-0";

export function usePanelCovers(): boolean {
  const narrow = useMediaQuery(PANEL_COVERS_QUERY);
  const width = useSyncExternalStore(subscribePanel, () =>
    panelState().open ? panelState().width : undefined
  );
  return width === "wide" || (width !== undefined && narrow);
}
