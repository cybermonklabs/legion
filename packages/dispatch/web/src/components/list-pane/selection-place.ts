import { type RefObject, useRef } from "react";

import { askMovedTo, changedAskOf } from "../../features/inbox/answer-changes";
import { type InboxListRow, rowId } from "../../features/inbox/list-row";
import type { InboxSection } from "../../features/inbox/sections";
import type { KeepBegun } from "./keep-start";

export interface PlacedRow {
  group: string;
  row: InboxListRow;
  section: InboxSection;
}

interface Neighbours {
  above: string | undefined;
  below: string | undefined;
}

export interface SelectionPlace {
  notePlace: (held: boolean) => void;
  stoodAt: (visible: readonly PlacedRow[]) => number;
  neighbourOfSelected: () => string | undefined;
  movedSelected: () => string | undefined;
  nextAfterSelected: () => string | undefined;
}

export function useSelectionPlace(
  presented: RefObject<readonly PlacedRow[]>,
  selectedId: string | undefined,
  keepBegun: (id: string) => KeepBegun | undefined
): SelectionPlace {
  const stoodBetween = useRef<Neighbours>({ above: undefined, below: undefined });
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
