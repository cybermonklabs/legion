import { useSyncExternalStore } from "react";

import { importWhenOnline } from "../../shell/DeploymentResilience";
import { importRunView, type RunViewParts } from "./run-view-loader";

let loaded: RunViewParts | undefined;
let loading: Promise<void> | undefined;
const hearers = new Set<() => void>();

export function loadRunView(): Promise<void> {
  loading ??= importWhenOnline(importRunView).then(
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

export function runViewLoaded(): boolean {
  return loaded !== undefined;
}

function hearLoaded(hear: () => void): () => void {
  hearers.add(hear);
  return () => hearers.delete(hear);
}

export function useRunView(): RunViewParts | undefined {
  return useSyncExternalStore(hearLoaded, () => loaded);
}

export function resetRunView(): void {
  loaded = undefined;
  loading = undefined;
}
