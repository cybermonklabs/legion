import { useEffect, useState } from "react";

const SETTLE_HOLD_MS = 450;
const SETTLE_WAIT_MS = 3000;

export interface DraftReveal {
  readonly markdown: string | undefined;
  readonly revealing: boolean;
}

export function useDraftReveal(
  frame: string | undefined,
  settled: string | undefined,
  settledDrawn: boolean,
  placeReady = true
): DraftReveal {
  const [shown, setShown] = useState<string | undefined>(undefined);
  const target = frame ?? (shown === undefined ? undefined : settled);
  const done = frame === undefined && shown !== undefined && shown === target;
  useEffect(() => {
    setShown(target);
  }, [target]);
  useEffect(() => {
    if (!done) return undefined;
    const wait = settledDrawn ? (placeReady ? 0 : SETTLE_HOLD_MS) : SETTLE_WAIT_MS;
    const release = window.setTimeout(() => setShown(undefined), wait);
    return () => window.clearTimeout(release);
  }, [done, settledDrawn, placeReady]);
  return {
    markdown: shown,
    revealing: shown !== undefined && target !== undefined && !(done && settledDrawn),
  };
}
