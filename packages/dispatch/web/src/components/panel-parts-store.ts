import { useSyncExternalStore } from "react";

import { importWhenOnline } from "../features/shell/DeploymentResilience";
import { importPanelParts, type PanelParts } from "./panel-parts-loader";

let loaded: PanelParts | undefined;
let loading: Promise<void> | undefined;
const hearers = new Set<() => void>();

export function loadPanelParts(): Promise<void> {
  loading ??= importWhenOnline(importPanelParts).then(
    (parts) => {
      loaded = parts;
      for (const hear of hearers) hear();
    },
    (error: unknown) => {
      loading = undefined;
      throw error;
    }
  );
  return loading;
}

function hearLoaded(hear: () => void): () => void {
  hearers.add(hear);
  return () => hearers.delete(hear);
}

export function usePanelParts(): PanelParts | undefined {
  return useSyncExternalStore(hearLoaded, () => loaded);
}

export function resetPanelParts(): void {
  loaded = undefined;
  loading = undefined;
}
