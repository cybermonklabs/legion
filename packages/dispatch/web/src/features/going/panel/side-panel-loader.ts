import { useQuery } from "@tanstack/react-query";
import { lazy, useEffect, useSyncExternalStore } from "react";

import { whoAmIQuery } from "../../../api/queries";
import { importWhenOnline } from "../../shell/DeploymentResilience";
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
  const login = useQuery(whoAmIQuery()).data?.login;
  useEffect(() => {
    if (login !== undefined) resumePanel(login);
  }, [login]);
  return useSyncExternalStore(subscribePanel, () => panelState().open);
}

export const PANEL_DOCKED_WIDTH = "420px";

export function usePanelDocks(): boolean {
  return useSyncExternalStore(subscribePanel, () => {
    const state = panelState();
    return state.open && state.width === "side";
  });
}
