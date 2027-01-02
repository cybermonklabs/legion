import { Component, type ReactNode, useSyncExternalStore } from "react";

import { NO_MARKS, type OwnMarks } from "./own-marks";
import type { ListRow, PlacedRow } from "./selection-place";

/** The row under the reader's hand a list held, and the words it was held under. */
interface HeldUnder {
  readonly id: string;
  readonly words: string;
}

/** The reader's Assign to me and hand-on writes as the page's last commit left them: the asks
 *  whose write of each kind was out at that commit, and those whose write landed while the list
 *  still drew their rows. */
export interface DrawnTakes {
  readonly assignsOut: ReadonlySet<string>;
  readonly handOnsOut: ReadonlySet<string>;
  readonly landed: ReadonlySet<string>;
}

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
  /** The row under the reader's hand the list held at that commit, by id, and the typed words it
   *  was held under (`searchWords`, joined): it stays held while the reader's words are those,
   *  whatever the server does to the text they search. */
  readonly heldUnder: HeldUnder | undefined;
  /** The marks of the reader's own writes the page reads off them after each commit - a snooze,
   *  an Assign to me or a hand-on out or failed, or the bar's snooze while it is pending - by ask:
   *  null while the write lasts, else the page's commit it ended at (`Inbox`'s `markWrites`). */
  readonly writtenHere: ReadonlyMap<string, number | null>;
  /** The reader's Assign to me and hand-on writes as the page's last commit left them
   *  (`Inbox`'s `recordTakes`). */
  readonly takes: DrawnTakes;
  /** The marks of the list's own sends as the last change left them: a press's, a write's, or a
   *  commit's (`own-send-landing.ts`). */
  readonly own: OwnMarks;
}

const NOTHING_DRAWN: DrawnRecord<never> = {
  bands: { headings: [], layout: undefined, query: undefined },
  heldUnder: undefined,
  own: NO_MARKS,
  presented: [],
  takes: { assignsOut: new Set(), handOnsOut: new Set(), landed: new Set() },
  writtenHere: new Map(),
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

function sameHeld(drawn: HeldUnder | undefined, next: HeldUnder | undefined): boolean {
  return (
    drawn === next ||
    (drawn !== undefined &&
      next !== undefined &&
      drawn.id === next.id &&
      drawn.words === next.words)
  );
}

function sameIds(drawn: ReadonlySet<string>, next: ReadonlySet<string>): boolean {
  return drawn.size === next.size && [...next].every((id) => drawn.has(id));
}

function sameTakes(drawn: DrawnTakes, next: DrawnTakes): boolean {
  return (
    sameIds(drawn.assignsOut, next.assignsOut) &&
    sameIds(drawn.handOnsOut, next.handOnsOut) &&
    sameIds(drawn.landed, next.landed)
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
 *  A commit writes it (`commit`) as it begins (`DrawnRecordCommit`), so every read of the commit
 *  after that - the anchor's before the DOM changes, every insertion, layout and passive effect,
 *  and the handlers - reads that commit's record (`committed`). The marks of the list's own sends
 *  are written too as a press, a write or a commit changes them (`own-send-landing.ts`). Render
 *  reads the record only through React's store hook (`useDrawnRecord`), and that snapshot moves
 *  to the new record (`publish`) in a passive effect the list declares after its store hook, once
 *  React has checked the snapshot the list rendered with, and in the page's last passive effect,
 *  after the page's own effects, which run after the list's, have written the page's marks. So a
 *  render reads the record as the last commit left it, and no write asks React for another
 *  render: `subscribe` never calls its listener.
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
    const heldUnder =
      !("heldUnder" in next) || sameHeld(drawn.heldUnder, next.heldUnder)
        ? drawn.heldUnder
        : next.heldUnder;
    const own = next.own ?? drawn.own;
    const writtenHere = next.writtenHere ?? drawn.writtenHere;
    const takes =
      next.takes === undefined || sameTakes(drawn.takes, next.takes) ? drawn.takes : next.takes;
    if (
      presented === drawn.presented &&
      bands === drawn.bands &&
      heldUnder === drawn.heldUnder &&
      own === drawn.own &&
      takes === drawn.takes &&
      writtenHere === drawn.writtenHere
    ) {
      return;
    }
    this.#committed = { bands, heldUnder, own, presented, takes, writtenHere };
  }

  /** Moves the snapshot renders read to the record as it stands: the list's passive effect calls
   *  it, and the page's last one, after the page's own effects have written their marks. */
  publish(): void {
    this.#published = this.#committed;
  }
}

/** The record of the list's last commit, for render. */
export function useDrawnRecord<Row extends ListRow>(records: DrawnRecords<Row>): DrawnRecord<Row> {
  return useSyncExternalStore(records.subscribe, records.snapshot, records.snapshot);
}

interface DrawnRecordCommitProps<Row extends ListRow> {
  readonly records: DrawnRecords<Row>;
  /** What the render that draws this writes into the record, from the record as its commit finds
   *  it; none where the render draws no rows - the page still reading - as such a commit writes
   *  nothing. */
  readonly write: ((drawn: DrawnRecord<Row>) => Partial<DrawnRecord<Row>>) | undefined;
}

function writeDrawn<Row extends ListRow>({ records, write }: DrawnRecordCommitProps<Row>): void {
  if (write !== undefined) records.commit(write(records.committed()));
}

/** Writes what its list drew into the list's record as the commit that draws it begins, before
 *  any of the list's parts reads the DOM it is about to change: drawn first in the list, it
 *  writes before the reads of the parts after it (`ViewportAnchor`'s leaving rows, read against
 *  the rows the list's own sends hold), and before every insertion, layout and passive effect of
 *  the commit. A list drawn for the first time writes as it mounts, before the layout effects of
 *  the parts after it. */
export class DrawnRecordCommit<Row extends ListRow> extends Component<
  DrawnRecordCommitProps<Row>,
  object,
  null
> {
  componentDidMount(): void {
    writeDrawn(this.props);
  }

  getSnapshotBeforeUpdate(): null {
    writeDrawn(this.props);
    return null;
  }

  componentDidUpdate(): void {
    // The write is made before the commit changes the DOM (`getSnapshotBeforeUpdate`).
  }

  render(): ReactNode {
    return null;
  }
}
