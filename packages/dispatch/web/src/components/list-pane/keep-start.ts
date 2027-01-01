import { useLayoutEffect, useRef } from "react";

import { changedAskOf, changeEndPress } from "../../features/inbox/answer-changes";
import { type InboxListRow, rowId } from "../../features/inbox/list-row";
import { pressOfWrite, type WritePress } from "../focus-place";

export interface KeepBegun {
  readonly askId: string | undefined;
  readonly press: WritePress;
}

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

function madeAfterKeep(keep: KeepBegun | undefined, press: WritePress): boolean {
  return press !== null && press !== keep?.press;
}

export function changeEndAfterKeep(keep: KeepBegun | undefined, askId: string): WritePress {
  const press = changeEndPress(askId);
  return madeAfterKeep(keep, press) ? press : null;
}

export function pressAfterKeep(keep: KeepBegun | undefined, press: WritePress): boolean {
  return keep !== undefined && madeAfterKeep(keep, press);
}
