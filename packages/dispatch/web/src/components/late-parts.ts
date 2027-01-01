import { useEffect, useState, useSyncExternalStore } from "react";

import { importWhenOnline } from "../features/shell/DeploymentResilience";

export function lateParts<Parts>(ask: () => Promise<Parts>) {
  let loaded: Parts | undefined;
  let loading: Promise<void> | undefined;
  const hearers = new Set<() => void>();
  const hearLoaded = (hear: () => void) => {
    hearers.add(hear);
    return () => hearers.delete(hear);
  };
  return {
    load: (): Promise<void> => {
      loading ??= importWhenOnline(ask).then(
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
    },
    reset: (): void => {
      loaded = undefined;
      loading = undefined;
    },
    useParts: (): Parts | undefined => useSyncExternalStore(hearLoaded, () => loaded),
  };
}

export function useLateLoad(
  loaded: boolean,
  ask: () => Promise<void>
): { readonly onRetry: () => void; readonly retrying: boolean } | null {
  const [load, setLoad] = useState<"first" | "failed" | "again">("first");
  useEffect(() => {
    if (loaded || load === "failed") return;
    let drawn = true;
    ask().catch(() => {
      if (drawn) setLoad("failed");
    });
    return () => {
      drawn = false;
    };
  }, [ask, load, loaded]);
  return load === "first" ? null : { onRetry: () => setLoad("again"), retrying: load === "again" };
}
