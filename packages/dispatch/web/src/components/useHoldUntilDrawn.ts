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
  // The version the hold is on, a new object at every `hold`, so the deadline counts from the
  // latest one.
  const [heldOn, setHeldOn] = useState<{ readonly version: string | null } | null>(null);
  // Why the latest hold ended at its deadline, with the version it was on: the reason holds while
  // that version is drawn.
  const [late, setLate] = useState<{ readonly reason: string; readonly version: string | null }>();
  // The hold's part in the press's action, and the version it was begun on. It is kept apart
  // from `heldOn`, so it ends even where the state that put the hold on never commits: the
  // version changed in the same batch, or the component went.
  const open = useRef<{ readonly answered: () => void; readonly version: string | null } | null>(
    null
  );
  // The version the latest commit drew, undefined while the component is not mounted.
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
  // A new version ends the hold. It is let go during render, so the effect's cleanup clears the
  // hold's timer then, and the timer does not run on to its end.
  if (heldOn !== null && heldOn.version !== version) setHeldOn(null);
  useEffect(() => {
    if (heldOn === null) return;
    const bound = window.setTimeout(() => {
      setHeldOn(null);
      setLate({ reason: unsettledReason(SEND_DEADLINE_MS), version: heldOn.version });
    }, SEND_DEADLINE_MS);
    return () => window.clearTimeout(bound);
  }, [heldOn]);
  // The hold's part in the press's action ends in the commit that lets the hold go, at a new
  // version or at the deadline, and in the commit that draws a version other than the one it was
  // begun on.
  useEffect(() => {
    const begun = open.current;
    if (begun === null || (heldOn !== null && begun.version === version)) return;
    open.current = null;
    begun.answered();
  }, [heldOn, version]);
  return [
    heldOn !== null && heldOn.version === version,
    // Begun at the call, as the write lands, on the press the write began under, rather than in
    // the commit that puts the hold on, which comes a task or more later, by when that press could
    // have ended.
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
