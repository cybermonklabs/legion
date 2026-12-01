import { type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useRef, useState } from "react";

import { invalidateWaitingForPaused } from "../../api/query-client";
import { readWithinBound, unsettledReason } from "../../api/read-bound";
import { holdHandOff, type WritePress } from "../../components/focus-place";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";

/** Why the latest hold of `useHoldUntilDrawn` has not drawn its update, once a bound ended the
 *  wait for it, with the version it was on: the line that says it holds while that version is
 *  drawn. */
interface Undrawn {
  readonly reason: string;
  readonly version: string | null;
}

/** What `useHoldUntilDrawn` answers its component: the line that says why its update is not
 *  drawn is said as a read's that has not settled (`unsettledLine`). */
interface HoldUntilDrawn {
  /** Whether the hold is on. */
  readonly held: boolean;
  /** Puts the hold on, as the write lands, for the press the write began under. */
  readonly hold: (press: WritePress) => void;
  /** Why the update the latest hold waits for is not drawn, once a bound ended the wait for it. */
  readonly unsettled: string | undefined;
  /** The Retry of the line that says `unsettled`. */
  readonly readAgain: () => void;
  /** Whether that Retry is held, while the read it made is out. */
  readonly retrying: boolean;
}

/**
 * A hold on the controls of a component whose write has landed while the update that carries
 * the write is still to be drawn. `version` is the write time of the record the component draws.
 * The hold is on while `version` is still the one of the render whose `hold` was called. The
 * update that carries the write brings a new version, or takes the component away, and the hold
 * ends then. So a control the reader pressed stays held until that update. The hold keeps the
 * armed hand-off of the reader's press that made the write live (`holdHandOff`) from the call of
 * `hold` until the commit that ends it, so a loss that update makes is still the press's doing
 * (`causedByReader`). `hold` is handed that press, the one the write began under
 * (`pressOfWrite`), since it is called as the write lands, by when the reader may have pressed
 * again: a later press is no doing of this write's. No component's hand-off answers for the
 * controls of either caller - the Delivery page's settings form, which the timeline replaces,
 * and the Session groups editor, a dialog of its own - so a control that update takes away leaves
 * the focus where the browser leaves it. An update that never comes ends the hold at the app's
 * write deadline (`SEND_DEADLINE_MS`), counted from the latest `hold`, so no control is ever
 * locked, and the hold then says why that update is not drawn, in a read's words for a wait that
 * bound ended (`unsettledReason`), until the update comes, the component goes or the next `hold`
 * begins. Answers whether the hold is on, what puts it on, that reason, and that reason's Retry
 * and whether it is held (below): `hold` is called as the write lands, never on a refusal, whose
 * control comes back with its error at once. A `hold` of a render whose version a later commit
 * has already replaced, or of a component no longer mounted, puts on no hold: the update it
 * would wait for is already drawn, or nothing is left to hold.
 *
 * The line that says why offers a Retry (`readAgain`): it reads `readKey` again, the read the
 * component's record comes by, waiting on a fetch the network has paused
 * (`invalidateWaitingForPaused`), under the read bound (`readWithinBound`), and never makes the
 * write again. While that read is out the line stays, its Retry held (`retrying`), with the
 * hand-off of the Retry's own press kept live (`holdHandOff`), since the read begins at that
 * press: a line the read takes away is still the press's doing. The line goes once a commit draws
 * a new version, as it does for the update itself; where the bound ends the read first, the line
 * says why that read has not settled, and its Retry is pressable again. A read that settles with
 * the version unchanged leaves the line as it was, its Retry pressable. The next `hold` forgets
 * the line and the Retry's read with it.
 */
export function useHoldUntilDrawn(version: string | null, readKey: QueryKey): HoldUntilDrawn {
  const client = useQueryClient();
  // The version the hold is on, a new object at every `hold`, so the deadline counts from the
  // latest one.
  const [heldOn, setHeldOn] = useState<{ readonly version: string | null } | null>(null);
  // Why the latest hold ended at its deadline, with the version it was on: the reason holds while
  // that version is drawn. A Retry whose read the read bound ended puts its own reason in its
  // place.
  const [late, setLate] = useState<Undrawn>();
  // The line the reader's Retry was pressed on, while the read it made is out (`readAgain`): the
  // line's Retry is held while that line is the one said.
  const [reading, setReading] = useState<Undrawn>();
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
  return {
    held: heldOn !== null && heldOn.version === version,
    // Begun at the call, as the write lands, on the press the write began under, rather than in
    // the commit that puts the hold on, which comes a task or more later, by when that press could
    // have ended.
    hold: (press) => {
      if (drawn.current !== version) return;
      open.current?.answered();
      open.current = { answered: holdHandOff(press), version };
      setLate(undefined);
      setHeldOn({ version });
    },
    unsettled: late?.version === version ? late.reason : undefined,
    // The Retry of the line this render says: its read's end lets the Retry go, and where the
    // bound ended it, says why in that line's place, unless a later hold or Retry took it.
    readAgain: () => {
      const over = late;
      if (over === undefined || over.version !== version) return;
      setReading(over);
      const answered = holdHandOff();
      void readWithinBound(invalidateWaitingForPaused(client, readKey)).then((unsettled) => {
        answered();
        setReading((current) => (current === over ? undefined : current));
        if (unsettled === undefined) return;
        setLate((current) =>
          current === over ? { reason: unsettled, version: over.version } : current
        );
      });
    },
    retrying: reading !== undefined && reading === late,
  };
}
