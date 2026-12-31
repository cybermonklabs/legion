import { lazy, useEffect, useSyncExternalStore } from "react";

import { importWhenOnline } from "../../shell/DeploymentResilience";
import { COMPACT_VIEWPORT_QUERY, useMediaQuery } from "../../shell/useDialog";
import { panelState, resumePanel, subscribePanel } from "./panel-store";
import type { SidePanel } from "./SidePanel";

let loading: Promise<{ default: typeof SidePanel }> | undefined;

export function preloadSidePanel(): Promise<{ default: typeof SidePanel }> {
  if (loading === undefined) {
    loading = importWhenOnline(() => import("./SidePanel")).then((module) => ({
      default: module.SidePanel,
    }));
    void loading.catch(() => undefined);
  }
  return loading;
}

export const LazySidePanel = lazy(preloadSidePanel);

export function usePanelOpen(): boolean {
  useEffect(() => resumePanel(), []);
  return useSyncExternalStore(subscribePanel, () => panelState().open);
}

export const PANEL_DOCKED_WIDTH = "26rem";

export function usePanelDocks(): boolean {
  return useSyncExternalStore(subscribePanel, () => {
    const state = panelState();
    return state.open && state.width === "side";
  });
}

export function usePanelCovers(): boolean {
  const compact = useMediaQuery(COMPACT_VIEWPORT_QUERY);
  const width = useSyncExternalStore(subscribePanel, () =>
    panelState().open ? panelState().width : undefined
  );
  return width === "wide" || (width !== undefined && compact);
}
