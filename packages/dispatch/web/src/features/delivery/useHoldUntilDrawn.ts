import { useEffect, useLayoutEffect, useRef, useState } from "react";

import { unsettledReason } from "../../api/read-bound";
import { holdHandOff, type WritePress } from "../../components/focus-place";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";

export function useHoldUntilDrawn(
  version: string | null
): readonly [held: boolean, hold: (press: WritePress) => void, undrawn: string | undefined] {
  const [heldOn, setHeldOn] = useState<{ readonly version: string | null } | null>(null);
  const [late, setLate] = useState<{ readonly reason: string; readonly version: string | null }>();
  const open = useRef<{ readonly answered: () => void; readonly version: string | null } | null>(
    null
  );
  const drawn = useRef<string | null | undefined>(undefined);
  useLayoutEffect(() => {
    drawn.current = version;
  }, [version]);
  useLayoutEffect(
    () => () => {
      drawn.current = undefined;
      open.current?.answered();
      open.current = null;
    },
    []
  );
  if (heldOn !== null && heldOn.version !== version) setHeldOn(null);
  useEffect(() => {
    if (heldOn === null) return;
    const bound = window.setTimeout(() => {
      setHeldOn(null);
      setLate({ reason: unsettledReason(SEND_DEADLINE_MS), version: heldOn.version });
    }, SEND_DEADLINE_MS);
    return () => window.clearTimeout(bound);
  }, [heldOn]);
  useEffect(() => {
    const begun = open.current;
    if (begun === null || (heldOn !== null && begun.version === version)) return;
    open.current = null;
    begun.answered();
  }, [heldOn, version]);
  return [
    heldOn !== null && heldOn.version === version,
    (press) => {
      if (drawn.current !== version) return;
      open.current?.answered();
      open.current = { answered: holdHandOff(press), version };
      setLate(undefined);
      setHeldOn({ version });
    },
    late?.version === version ? late.reason : undefined,
  ];
}
