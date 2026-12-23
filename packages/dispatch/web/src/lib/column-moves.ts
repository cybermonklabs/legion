import { thePageLeftItAtThisTop, whereThePageLeftIt } from "./readers-offset";

/** What moved a column at one of its scrolls other than the page's own write: how far down
 *  (`by`), and whether that was the browser putting it up to an end now short of where it stood
 *  (`clamped`). */
export interface ColumnMove {
  readonly by: number;
  readonly clamped: boolean;
}

/**
 * Reads `column`'s scrolls, one call for each scroll heard, in order: what moved it other than the
 * page, or nothing where it stands where it stood at its last scroll or where the page's own last
 * write left it (`moveTheBox`, `thePageLeftItAtThisTop`). It starts from where the column stands now,
 * or from `at` for a column first heard of at a scroll. The Inbox's section hold reads the column
 * so (`holdsOn`, `features/inbox/pane-placement.ts`), and so does the open's timing, which names a
 * move of the column that nobody on the page wrote as the reader's (`inbox-open-reader-watch.ts`).
 */
export function columnMoves(
  column: HTMLElement,
  at = column.scrollTop
): () => ColumnMove | undefined {
  // Where the column stood at its last scroll, and where the page had left it then.
  let stood = at;
  let left = whereThePageLeftIt(column);
  return () => {
    const top = column.scrollTop;
    const record = whereThePageLeftIt(column);
    // The page's write is where the column stood before this scroll, where the page has written
    // it since the last one: a browser reports one scroll for every move of a frame.
    const before = record !== undefined && record !== left ? record : stood;
    stood = top;
    left = record;
    if (top === before || thePageLeftItAtThisTop(column)) {
      return undefined;
    }
    // Clamped: put up to an end that is now short of where the column stood. Whole pixels, as
    // the browser reports both heights, of a column whose offset may be a fraction.
    return {
      by: top - before,
      clamped: top < before && top >= column.scrollHeight - column.clientHeight - 1,
    };
  };
}
