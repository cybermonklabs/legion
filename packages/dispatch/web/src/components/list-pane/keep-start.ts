import { useInsertionEffect, useLayoutEffect, useRef } from "react";

import { changedAskOf, changeEndPress } from "../../features/inbox/answer-changes";
import { pressOfWrite, type WritePress } from "../focus-place";
import type { KeepBegun, ListRow } from "./selection-place";

export function useKeepStart<Row extends ListRow>(
  keptRow: () => Row | undefined,
  idOf: (row: Row) => string
): (id: string) => KeepBegun | undefined {
  const commits = useRef(0);
  const record = useRef<(KeepBegun & { id: string; endedIn: number | undefined }) | null>(null);
  useInsertionEffect(() => {
    commits.current += 1;
  });
  useLayoutEffect(() => {
    const thisCommit = commits.current;
    const row = keptRow();
    const start = record.current;
    if (row === undefined) {
      if (start === null) return;
      if (start.endedIn === undefined) record.current = { ...start, endedIn: thisCommit };
      else if (start.endedIn !== thisCommit) record.current = null;
      return;
    }
    const id = idOf(row);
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
