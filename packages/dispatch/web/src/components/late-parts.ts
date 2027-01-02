import { useEffect, useState, useSyncExternalStore } from "react";

import { importWhenOnline } from "../features/shell/DeploymentResilience";
import { valueStore } from "../lib/value-store";

export function lateParts<Parts>(ask: () => Promise<Parts>) {
  const loaded = valueStore<Parts | undefined>(undefined);
  let loading: Promise<void> | undefined;
  return {
    load: (): Promise<void> => {
      loading ??= importWhenOnline(ask).then(loaded.set, (error: unknown) => {
        loading = undefined;
        throw error;
      });
      return loading;
    },
    reset: (): void => {
      loaded.set(undefined);
      loading = undefined;
    },
    useParts: (): Parts | undefined => useSyncExternalStore(loaded.subscribe, loaded.get),
  };
}

export function useLoadAfterDraw(ask: () => Promise<void>): void {
  useEffect(() => {
    setTimeout(() => void ask().catch(() => undefined), 0);
  }, [ask]);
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
