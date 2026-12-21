import { useLayoutEffect, useRef } from "react";

import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { changedAskOf, changeEndPress } from "./answer-changes";
import { type InboxListRow, rowId } from "./list-row";

/** The start of the column's keep of a row past the list (`useKeepStart`): the press live at the
 *  commit the keep began, and the ask a change on the row changes (`changedAskOf`). */
export interface KeepBegun {
  readonly askId: string | undefined;
  readonly press: WritePress;
}

/**
 * The column's record of where its keep of a row past the list began, written in the commit the
 * keep begins: the press live then is no act on a row the reader saw kept, so their act counts on
 * the kept row only under a later press (`changeEndAfterKeep`). The record answers for the row
 * while the column keeps it and in the commit that ends the keep, when the hand-offs read why the
 * row went; from the next commit it answers nothing, so a row kept once and listed again is a
 * listed row like any other. `keptRow` is the row the column keeps past the list now, read after
 * the commit. Call it before the effects that settle the selection, which read the record.
 * Answers the record for the row with this id, if it answers.
 */
export function useKeepStart(
  keptRow: () => InboxListRow | undefined
): (id: string) => KeepBegun | undefined {
  const renders = useRef(0);
  renders.current += 1;
  const thisRender = renders.current;
  const record = useRef<(KeepBegun & { id: string; endedIn: number | undefined }) | null>(null);
  useLayoutEffect(() => {
    const row = keptRow();
    const start = record.current;
    if (row === undefined) {
      // The render names the commit, so a second run of this effect for the commit that ended the
      // keep keeps its record.
      if (start === null) return;
      if (start.endedIn === undefined) record.current = { ...start, endedIn: thisRender };
      else if (start.endedIn !== thisRender) record.current = null;
      return;
    }
    const id = rowId(row);
    if (start !== null && start.endedIn === undefined && start.id === id) return;
    record.current = {
      id,
      askId: changedAskOf(row),
      press: pressOfWrite(),
      endedIn: undefined,
    };
  });
  return (id) => (record.current?.id === id ? record.current : undefined);
}

/** Whether `press` is live and is not the press live as the column began keeping the item
 *  (`keep`): any live press, where the column keeps none. */
function madeAfterKeep(keep: KeepBegun | undefined, press: WritePress): boolean {
  return press !== null && press !== keep?.press;
}

/** The press of the reader's own act that ended the change of `askId`'s answer
 *  (`changeEndPress`), where it was made after the column began keeping the item (`keep`), or the
 *  column keeps none; else null. A press live before the keep began - a Save another tab's read
 *  overtook - ended the change of an item the reader did not see kept. */
export function changeEndAfterKeep(keep: KeepBegun | undefined, askId: string): WritePress {
  const press = changeEndPress(askId);
  return madeAfterKeep(keep, press) ? press : null;
}

/** Whether `press` is a live press made after the column began keeping the item (`keep`): the
 *  reader's own act on what they see there. False where the column keeps none. */
export function pressAfterKeep(keep: KeepBegun | undefined, press: WritePress): boolean {
  return keep !== undefined && madeAfterKeep(keep, press);
}
