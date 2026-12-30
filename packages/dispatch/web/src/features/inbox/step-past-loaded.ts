import { type RefObject, useEffect, useLayoutEffect, useRef, useState } from "react";

export interface WaitingStep {
  readonly event: Event;
  readonly from: string;
  readonly inRange: boolean;
}

const READER_ACTS = ["keydown", "pointerdown"] as const;

export function useStepPastLoaded({
  land,
  moreBehind,
  neighbour,
  nextCursor,
  readMore,
  selectedNow,
}: {
  land: (step: WaitingStep) => void;
  moreBehind: boolean;
  neighbour: (delta: 1, from: string) => string | undefined;
  nextCursor: string | undefined;
  readMore: () => void;
  selectedNow: RefObject<string | undefined>;
}): (step: WaitingStep) => void {
  const [waiting, setWaiting] = useState<WaitingStep | undefined>(undefined);
  const askedCursor = useRef<string | undefined>(undefined);
  const landNow = useRef(land);
  useLayoutEffect(() => {
    landNow.current = land;
  });
  useEffect(() => {
    if (waiting === undefined) return;
    const listening = new AbortController();
    const options = { capture: true, signal: listening.signal };
    for (const act of READER_ACTS) {
      document.addEventListener(act, () => setWaiting(undefined), options);
    }
    return () => listening.abort();
  }, [waiting]);
  useEffect(() => {
    if (waiting === undefined) return;
    if (selectedNow.current !== waiting.from) {
      setWaiting(undefined);
    } else if (neighbour(1, waiting.from) !== undefined) {
      setWaiting(undefined);
      queueMicrotask(() => landNow.current(waiting));
    } else if (!moreBehind) {
      setWaiting(undefined);
    } else if (nextCursor !== undefined) {
      if (askedCursor.current === nextCursor) {
        setWaiting(undefined);
        return;
      }
      askedCursor.current = nextCursor;
      readMore();
    }
  });
  return (step) => {
    askedCursor.current = undefined;
    setWaiting(step);
  };
}
