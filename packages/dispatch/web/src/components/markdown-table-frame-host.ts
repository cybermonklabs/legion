import type { MarkdownTableColumn, ParsedMarkdownTable } from "./markdown-table-cells";

/**
 * What a place that draws a Markdown table hands its frame (`MarkdownTableFrame.tsx`): the
 * elements of the frame's DOM (the shape `markdown-table-dom-host.ts` builds for a painted post,
 * and the editor's node views build for a document), what the frame reads at its first draw, and
 * the two things only the place can do to its own rows. The frame draws its controls into these
 * elements and keeps its view in the page's store (`markdown-table-state.ts`), never in them.
 */
export interface MarkdownTableFrameHost {
  /** The frame's React key: a frame drawn again with a host of the same id - a post painted
   *  again - is the same frame, which keeps what the reader is doing in it, as the focus in its
   *  search box and an open column filter. Unique among the hosts a place hands over at once. */
  readonly id: string;
  /** The key of the table's view in the store. */
  readonly stateKey: string;
  /** The frame (`TABLE_FRAME_MARKS.frame`). */
  readonly frame: HTMLElement;
  /** The line above the table (`TABLE_FRAME_MARKS.bar`). */
  readonly bar: HTMLElement;
  /** The box that scrolls sideways (`TABLE_FRAME_MARKS.scroll`). */
  readonly scrollBox: HTMLElement;
  readonly table: HTMLTableElement;
  /** The `<colgroup>` the frame writes a `<col>` per column into once a width changes. */
  readonly colgroup: HTMLTableColElement;
  /** Each header cell, with the slot its sort control and filter go in and the slot of the edge
   *  a drag resizes its column by. */
  readonly headers: readonly {
    readonly cell: HTMLTableCellElement;
    readonly controls: HTMLElement;
    readonly resize: HTMLElement;
  }[];
  /** Each column's key and label, read from the table node's header row (`readTableColumns`),
   *  cheap at the first draw. */
  readonly columns: readonly MarkdownTableColumn[];
  /** How many body rows the table has, cheap at the first draw. */
  readonly rowCount: number;
  /** The table as the sort, the search and the filters read it; called only once one of them
   *  needs it. */
  readTable(): ParsedMarkdownTable;
  /** Moves when the table's content changes: a peer's edit, a repaint. */
  readonly revision: number;
  /** A live editor that takes edits. */
  readonly takesEdits: boolean;
  /** Whether the frame owns the scroll box's tab stop: false inside a row of the new issue page,
   *  whose `RowText` owns it. */
  readonly ownsScrollStop: boolean;
  /** Whether the place drew the line above the table at rest itself (`drawRestingLine`), so the
   *  frame draws nothing until its first use: a pointer over it, the focus in it, an idle
   *  browser. */
  readonly restingLine?: boolean;
  /** Shows the body rows `order` names, in that order; null shows every row, in the order of the
   *  document. An editor's table is frozen while it shows an order - no edit changes it, and its
   *  own body rows hide - and takes edits again with null. */
  showRows(order: readonly number[] | null): void;
}
