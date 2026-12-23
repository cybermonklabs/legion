import { useEffect, useLayoutEffect, useRef, useState } from "react";

import { unsettledReason } from "../api/read-bound";
import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import { holdHandOff, type WritePress } from "./focus-place";

/**
 * A hold on the controls of a component whose write has landed while the update that carries the
 * write is still to be drawn. `version` names what the component draws, such as the write time of
 * its record or the id of the turn it shows. The hold is on while `version` is still the one of the
 * render whose `hold` was called. The update that carries the write brings a new version, or takes
 * the component away, and the hold ends then. So a control the reader pressed stays held until that
 * update. The hold keeps the armed hand-off of the reader's press that made the write live
 * (`holdHandOff`) from the call of `hold` until the commit that ends it, so a loss that update
 * makes is still the press's doing (`causedByReader`). `hold` is handed that press, the one the
 * write began under (`pressOfWrite`), since it is called as the write lands, by when the reader may
 * have pressed again: a later press is no doing of this write's. Its callers' controls have no
 * component's hand-off that answers for them, so without the hold a control that update takes away
 * would leave the focus where the browser leaves it. An update that never comes ends the hold at
 * the app's write deadline (`SEND_DEADLINE_MS`), counted from the latest `hold`, so no control is
 * ever locked, and the hold then says why that update is not drawn, in a read's words for a wait
 * that bound ended (`unsettledReason`), until the update comes, the component goes or the next
 * `hold` begins. Answers whether the hold is on, what puts it on, and that reason: `hold` is called
 * as the write lands, never on a refusal, whose control comes back with its error at once. The
 * press of a write that ended leaving open whether it was made is kept live by the write store
 * instead (`pressFollowsWrite`), with no hold on the controls. A `hold` of a render whose version
 * a later commit has already replaced, or of a component no longer mounted, puts on no hold: the
 * update it would wait for is already drawn, or nothing is left to hold.
 */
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
