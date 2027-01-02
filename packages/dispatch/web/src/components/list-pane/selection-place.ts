import { type RefObject, useRef } from "react";

import { askMovedTo, changedAskOf } from "../../features/inbox/answer-changes";
import type { InboxSection } from "../../features/inbox/sections";
import type { WritePress } from "../focus-place";

export interface KeepBegun {
  readonly askId: string | undefined;
  readonly press: WritePress;
}

export interface ListRow {
  readonly kind: string;
}

export interface PlacedRow<Row extends ListRow> {
  group: string;
  row: Row;
  section: InboxSection;
}

export interface Neighbours {
  above: string | undefined;
  below: string | undefined;
  of: string | undefined;
}

export interface SelectionPlace<Row extends ListRow> {
  notePlace: (held: boolean) => void;
  placeOfSelected: () => Neighbours | undefined;
  stoodAt: (visible: readonly PlacedRow<Row>[], between?: Neighbours) => number;
  neighbourOfSelected: () => string | undefined;
  movedSelected: () => string | undefined;
  nextAfterSelected: () => string | undefined;
}

export function useSelectionPlace<Row extends ListRow>(
  presented: RefObject<readonly PlacedRow<Row>[]>,
  selectedId: string | undefined,
  keepBegun: (id: string) => KeepBegun | undefined,
  idOf: (row: Row) => string
): SelectionPlace<Row> {
  const stoodBetween = useRef<Neighbours>({ above: undefined, below: undefined, of: undefined });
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
    const first = presented.current.find(({ row }) => idOf(row) !== selectedId);
    return first === undefined ? undefined : idOf(first.row);
  };
  const notePlace = (held: boolean): void => {
    if (selectedId === undefined) {
      stoodBetween.current = { above: undefined, below: undefined, of: undefined };
      selectedAsk.current = undefined;
      return;
    }
    if (held) return;
    const visible = presented.current;
    const at = visible.findIndex(({ row }) => idOf(row) === selectedId);
    if (at === -1) return;
    stoodBetween.current = {
      above: visible[at - 1] === undefined ? undefined : idOf(visible[at - 1].row),
      below: visible[at + 1] === undefined ? undefined : idOf(visible[at + 1].row),
      of: selectedId,
    };
    const placed = visible[at];
    selectedAsk.current = placed === undefined ? undefined : changedAskOf(placed.row);
  };
  const placeOfSelected = (): Neighbours | undefined =>
    stoodBetween.current.of === selectedId ? stoodBetween.current : undefined;
  const stoodAt = (
    visible: readonly PlacedRow<Row>[],
    { above, below }: Neighbours = stoodBetween.current
  ): number => {
    const belowAt = visible.findIndex((placed) => idOf(placed.row) === below);
    const aboveAt = visible.findIndex((placed) => idOf(placed.row) === above);
    return belowAt !== -1 ? belowAt : aboveAt !== -1 ? aboveAt + 1 : -1;
  };
  return {
    movedSelected,
    neighbourOfSelected,
    nextAfterSelected,
    notePlace,
    placeOfSelected,
    stoodAt,
  };
}
