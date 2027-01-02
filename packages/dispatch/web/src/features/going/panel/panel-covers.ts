import { useSyncExternalStore } from "react";

import { useMediaQuery } from "../../../hooks/useDialog";
import { panelState, subscribePanel } from "./panel-store";

export const PANEL_COVERS_QUERY = "(width < 56rem)";

export const PANEL_AT_SIDE =
  "fixed inset-0 min-[56rem]:sticky min-[56rem]:top-0 min-[56rem]:z-auto min-[56rem]:h-dvh min-[56rem]:w-[420px] min-[56rem]:shrink-0 min-[56rem]:order-3";

export const SHELL_BESIDE_PANEL = "min-[56rem]:flex min-[56rem]:flex-row";

export function usePanelCovers(): boolean {
  const narrow = useMediaQuery(PANEL_COVERS_QUERY);
  const width = useSyncExternalStore(subscribePanel, () =>
    panelState().open ? panelState().width : undefined
  );
  return width === "wide" || (width !== undefined && narrow);
}
