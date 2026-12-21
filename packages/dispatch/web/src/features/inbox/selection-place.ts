import { type RefObject, useRef } from "react";

import { askMovedTo, changedAskOf } from "./answer-changes";
import type { KeepBegun } from "./keep-start";
import { type InboxListRow, rowId } from "./list-row";
import type { InboxSection } from "./sections";

/** A row as the reader last saw it: the band it was drawn under and the turn band it sat in,
 *  whatever the server says now. */
export interface PlacedRow {
  /** The grouping band the row was drawn under, whichever Group by the list is on. */
  group: string;
  row: InboxListRow;
  section: InboxSection;
}

/** The rows a row of the reader's stood between, as they last saw it: either is undefined
 *  where it stood at that end of the list. */
interface Neighbours {
  above: string | undefined;
  below: string | undefined;
}

/** The selection's record of where its row stood (`useSelectionPlace`), and the lookups that read
 *  it. */
export interface SelectionPlace {
  /** Writes the record off the rows as the reader sees them (`presented`), once per commit. Where
   *  the list no longer holds the selected row the record stays as it was, and so it does while
   *  `held`: while a snooze that can take the selected row is out, where they are sent is read off
   *  the list as it stood when they deferred. The list keeps that row where it stood until the
   *  write lands, and moves it into `Snoozed` in the commit it lets go of it. */
  notePlace: (held: boolean) => void;
  /** The index in `visible` of the place the selected row held, read off the rows it stood
   *  between, or -1 where neither is among them. The row it stood above took its place; where it
   *  stood last there is no such row, and the row it stood below is the one before that place. */
  stoodAt: (visible: readonly PlacedRow[]) => number;
  /** The rows the selected one stood between, below first. */
  neighbourOfSelected: () => string | undefined;
  /** The row the list draws now for the selected row's ask under another id (`askMovedTo`). A
   *  row the column keeps past the list, or whose keep this commit ended, leaves by the rules for
   *  any row that leaves: what the list drew for its ask meanwhile did not move it. */
  movedSelected: () => string | undefined;
  /** Where the selection goes when the row it is on leaves the bands: the row its ask moved to,
   *  else the next row the reader can see after it, else the nearest above it, else - where it
   *  stood alone - the first other row the list draws now, at its place, so the column always
   *  shows something they can act on. Done lists a kept thread's ask under the ask's own id once
   *  the thread's row goes, say. */
  nextAfterSelected: () => string | undefined;
}

/**
 * Where the selected row (`selectedId`) stood when the list last held it: the rows it stood
 * between, either of them undefined where it stood at that end, rather than the one row the
 * selection would move to, because that one row cannot say where it stood. For the last row
 * there is nothing below, so the row above names it, and a step reading that as the row which
 * took its place walks up for `j` and over a row for `k`.
 *
 * One record for every way a row leaves - the reader's own answer, which takes it once the
 * server records it, their own snooze, which takes it once the write lands, and the server
 * withdrawing, resolving or answering the question elsewhere - written on every commit rather
 * than when it is wanted, because by then the row has gone. The commit that drops the row keeps
 * it: the row is gone from that commit's list, and where it was heading is exactly what the
 * selection's settling effect is about to read this for.
 */
export function useSelectionPlace(
  presented: RefObject<readonly PlacedRow[]>,
  selectedId: string | undefined,
  keepBegun: (id: string) => KeepBegun | undefined
): SelectionPlace {
  const stoodBetween = useRef<Neighbours>({ above: undefined, below: undefined });
  /** The ask a change on the selected row changes (`changedAskOf`), read with `stoodBetween`. */
  const selectedAsk = useRef<string | undefined>(undefined);
  const neighbourOfSelected = (): string | undefined =>
    stoodBetween.current.below ?? stoodBetween.current.above;
  const movedSelected = (): string | undefined =>
    selectedId === undefined || keepBegun(selectedId) !== undefined
      ? undefined
      : askMovedTo(
          presented.current.map(({ row }) => row),
          selectedAsk.current,
          selectedId
        );
  const nextAfterSelected = (): string | undefined => {
    const neighbour = movedSelected() ?? neighbourOfSelected();
    if (neighbour !== undefined) return neighbour;
    const first = presented.current.find(({ row }) => rowId(row) !== selectedId);
    return first === undefined ? undefined : rowId(first.row);
  };
  const notePlace = (held: boolean): void => {
    if (selectedId === undefined) {
      stoodBetween.current = { above: undefined, below: undefined };
      selectedAsk.current = undefined;
      return;
    }
    if (held) return;
    const visible = presented.current;
    const at = visible.findIndex(({ row }) => rowId(row) === selectedId);
    if (at === -1) return;
    stoodBetween.current = {
      above: visible[at - 1] === undefined ? undefined : rowId(visible[at - 1].row),
      below: visible[at + 1] === undefined ? undefined : rowId(visible[at + 1].row),
    };
    const placed = visible[at];
    selectedAsk.current = placed === undefined ? undefined : changedAskOf(placed.row);
  };
  const stoodAt = (visible: readonly PlacedRow[]): number => {
    const { above, below } = stoodBetween.current;
    const belowAt = visible.findIndex((placed) => rowId(placed.row) === below);
    const aboveAt = visible.findIndex((placed) => rowId(placed.row) === above);
    return belowAt !== -1 ? belowAt : aboveAt !== -1 ? aboveAt + 1 : -1;
  };
  return { movedSelected, neighbourOfSelected, nextAfterSelected, notePlace, stoodAt };
}
