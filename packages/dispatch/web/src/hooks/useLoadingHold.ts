import { useLayoutEffect, useState } from "react";

export const LOADING_HOLD_MS = 300;

let heldSince: number | undefined;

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
  return over;
}
