import { useSyncExternalStore } from "react";

import { COMPACT_VIEWPORT_QUERY, useMediaQuery } from "../../../hooks/useDialog";
import { panelState, subscribePanel } from "./panel-store";

export function usePanelCovers(): boolean {
  const compact = useMediaQuery(COMPACT_VIEWPORT_QUERY);
  const width = useSyncExternalStore(subscribePanel, () =>
    panelState().open ? panelState().width : undefined
  );
  return width === "wide" || (width !== undefined && compact);
}
