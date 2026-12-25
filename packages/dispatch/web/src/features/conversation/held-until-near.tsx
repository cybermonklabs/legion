import { type ReactNode, useCallback, useLayoutEffect, useRef, useSyncExternalStore } from "react";

import { type NearCards, useCardNear } from "../../lib/near-cards";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { type DeferredTurns, NO_DEFERRED_TURNS } from "./deferred-turns";

export function HeldUntilNear({
  cards,
  children,
  deferrable = false,
  deferred = NO_DEFERRED_TURNS,
  first = false,
  id,
  soon = false,
}: {
  cards: NearCards;
  children: ReactNode | ((drawn: boolean) => ReactNode);
  deferrable?: boolean;
  deferred?: DeferredTurns;
  first?: boolean;
  id: string;
  soon?: boolean;
}): ReactNode {
  const near = useCardNear(cards, id, first);
  const subscribe = useCallback(
    (listener: () => void) => deferred.subscribe(id, listener),
    [deferred, id]
  );
  const drawn = useSyncExternalStore(subscribe, () => deferred.drawn(id));
  const painted = useRef(false);
  const draw = painted.current || !deferrable || drawn || !deferred.defers;
  useLayoutEffect(() => {
    if (draw) painted.current = true;
  }, [draw]);
  useLayoutEffect(() => {
    if (soon && !draw) deferred.soon(id);
  }, [deferred, draw, id, soon]);
  const shown = typeof children === "function" ? children(draw) : children;
  if (!draw) return shown;
  return <ReferenceReadsHeld.Provider value={!near}>{shown}</ReferenceReadsHeld.Provider>;
}
