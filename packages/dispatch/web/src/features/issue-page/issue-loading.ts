import { useLayoutEffect, useState, useSyncExternalStore } from "react";

import { LOADING_HOLD_MS } from "../../lib/loading-hold";

let heldSince: number | undefined;
let frameShown = false;
const readers = new Set<() => void>();

function showFrame(shown: boolean): void {
  frameShown = shown;
  for (const read of readers) read();
}

function onFrameShown(read: () => void): () => void {
  readers.add(read);
  return () => void readers.delete(read);
}

export function useFrameShown(): boolean {
  return useSyncExternalStore(onFrameShown, () => frameShown);
}

export function useLoadingHold(): boolean {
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
    if (!over) return;
    showFrame(true);
    return () => showFrame(false);
  }, [over]);
  return over;
}
