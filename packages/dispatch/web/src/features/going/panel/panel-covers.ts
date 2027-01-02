import { useSyncExternalStore } from "react";

import { useMediaQuery } from "../../../hooks/useDialog";
import { panelState, subscribePanel } from "./panel-store";

// The panel stands beside the page wherever the page keeps about 480 px or more beside it, and
// covers the page below that. Below 80rem the navigation is a drawer, so the page has the whole
// window but the panel's 420 px: 56rem (896 px) leaves it 476 px. The query and the classes below
// name the same limit. Tailwind reads class names from the source, so each is written out whole.
export const PANEL_COVERS_QUERY = "(width < 56rem)";

// The docked panel: over the whole page below the limit, a column at the page's right from it up.
export const PANEL_AT_SIDE =
  "fixed inset-0 min-[56rem]:sticky min-[56rem]:top-0 min-[56rem]:z-auto min-[56rem]:h-dvh min-[56rem]:w-[420px] min-[56rem]:shrink-0 min-[56rem]:order-3";

// The app's shell while the panel stands beside the page: one row of the page and the panel.
export const SHELL_BESIDE_PANEL = "min-[56rem]:flex min-[56rem]:flex-row";

export function usePanelCovers(): boolean {
  const narrow = useMediaQuery(PANEL_COVERS_QUERY);
  const width = useSyncExternalStore(subscribePanel, () =>
    panelState().open ? panelState().width : undefined
  );
  return width === "wide" || (width !== undefined && narrow);
}
