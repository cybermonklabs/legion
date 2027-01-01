import { type ReactNode, useInsertionEffect, useSyncExternalStore } from "react";

import type { ListRow, PlacedRow } from "./selection-place";

/** The bands a list drew at a commit, in order, with their headings, the layout it drew them
 *  under - the grouping, or the Dismissed view - and the query that listed them. */
interface BandsDrawn {
  readonly headings: readonly { readonly key: string; readonly label: string | undefined }[];
  readonly layout: string | undefined;
  readonly query: string | undefined;
}

/** What a list drew at its last commit, which its next render reads back. */
export interface DrawnRecord<Row extends ListRow> {
  /** The rows the reader can see, in the order they see them. */
  readonly presented: readonly PlacedRow<Row>[];
  readonly bands: BandsDrawn;
}

const NOTHING_DRAWN: DrawnRecord<never> = {
  bands: { headings: [], layout: undefined, query: undefined },
  presented: [],
};

function samePlaced<Row extends ListRow>(
  drawn: readonly PlacedRow<Row>[],
  next: readonly PlacedRow<Row>[]
): boolean {
  return (
    drawn.length === next.length &&
    drawn.every(
      (placed, at) =>
        placed.row === next[at].row &&
        placed.group === next[at].group &&
        placed.section === next[at].section
    )
  );
}

function sameBands(drawn: BandsDrawn, next: BandsDrawn): boolean {
  return (
    drawn.layout === next.layout &&
    drawn.query === next.query &&
    drawn.headings.length === next.headings.length &&
    drawn.headings.every(
      (heading, at) =>
        heading.key === next.headings[at].key && heading.label === next.headings[at].label
    )
  );
}

/** The record of what one list drew, kept outside React.
 *
 *  A commit writes it (`commit`) from its insertion effects, so every layout effect, passive
 *  effect and handler after them reads that commit's record (`committed`). Render reads it only
 *  through React's store hook (`useDrawnRecord`), and that snapshot moves to the new record
 *  (`publish`) in a passive effect the list declares after its store hook, once React has checked
 *  the snapshot the list rendered with. So a render reads the record of the last commit, and no
 *  write asks React for another render: `subscribe` never calls its listener.
 *
 *  A commit that draws what the last one drew keeps the record as it was, so the next render
 *  reads the snapshot it read before: React lets a render that changes nothing else end there,
 *  where a new record would have it commit again. */
export class DrawnRecords<Row extends ListRow> {
  #committed: DrawnRecord<Row> = NOTHING_DRAWN;
  #published: DrawnRecord<Row> = NOTHING_DRAWN;

  readonly subscribe =
    (_listener: () => void): (() => void) =>
    () =>
      undefined;

  readonly snapshot = (): DrawnRecord<Row> => this.#published;

  committed(): DrawnRecord<Row> {
    return this.#committed;
  }

  commit(next: Partial<DrawnRecord<Row>>): void {
    const drawn = this.#committed;
    const presented =
      next.presented === undefined || samePlaced(drawn.presented, next.presented)
        ? drawn.presented
        : next.presented;
    const bands =
      next.bands === undefined || sameBands(drawn.bands, next.bands) ? drawn.bands : next.bands;
    if (presented === drawn.presented && bands === drawn.bands) return;
    this.#committed = { bands, presented };
  }

  publish(): void {
    this.#published = this.#committed;
  }
}

/** The record of the list's last commit, for render. */
export function useDrawnRecord<Row extends ListRow>(records: DrawnRecords<Row>): DrawnRecord<Row> {
  return useSyncExternalStore(records.subscribe, records.snapshot, records.snapshot);
}

/** Writes what its list drew into the list's record as the commit that draws it begins. Drawn
 *  with the placed list alone, so a commit that draws no rows - the page still reading - writes
 *  nothing. */
export function DrawnRecordCommit<Row extends ListRow>({
  record,
  records,
}: {
  readonly record: Partial<DrawnRecord<Row>>;
  readonly records: DrawnRecords<Row>;
}): ReactNode {
  useInsertionEffect(() => {
    records.commit(record);
  });
  return null;
}
