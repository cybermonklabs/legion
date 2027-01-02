import { useLayoutEffect, useState, useSyncExternalStore } from "react";

import { LOADING_HOLD_MS } from "../../lib/loading-hold";
import { valueStore } from "../../lib/value-store";

let heldSince: number | undefined;
const frameShown = valueStore(false);

export function useFrameShown(): boolean {
  return useSyncExternalStore(frameShown.subscribe, frameShown.get);
}

export function useLoadingHold(said = true): boolean {
  const [since] = useState(() => heldSince ?? performance.now());
  const [over, setOver] = useState(() => performance.now() - since >= LOADING_HOLD_MS);
  useLayoutEffect(() => {
    heldSince = since;
    const timer = setTimeout(() => setOver(true), since + LOADING_HOLD_MS - performance.now());
    return () => {
      heldSince = undefined;
      clearTimeout(timer);
    };
  }, [since]);
  useLayoutEffect(() => {
    if (!over || !said) return;
    frameShown.set(true);
    return () => frameShown.set(false);
  }, [over, said]);
  return over;
}
