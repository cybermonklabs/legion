import type { DrawnRow } from "./tree-fold";

/**
 * How the outline draws its rows at a cold open (dispatch://INFRA-6968's root R43: the first
 * screen of each view within 2.5 s, and no task over 200 ms after it). The commit that opens the
 * page's first frame draws the view's first rows alone, and the rest of the rows come after it in
 * chunks, each in a task of its own, below the rows already drawn (`useRowChunks.ts`), until
 * every row of every level is in the document. Drawn in that one commit, a conversation of 1,162
 * rows held the main thread for 2.6 s, and the page's first frame came at 3.6 s.
 *
 * This module is the numbers and the pure rule; it holds no React, so a browser row reads its
 * mark from it as well.
 */

/** The attribute the outline's tree carries while chunks of rows are still to come, and none
 *  once every row is drawn. A browser row that reads the rows waits until no outline has it
 *  (`e2e/issue-page.ts`'s `expectRowsDrawn`). */
export const ROWS_PENDING_ATTRIBUTE = "data-rows-pending";

/** The selector of an outline whose rows are still to come. */
export const ROWS_PENDING = `[${ROWS_PENDING_ATTRIBUTE}]`;

/** How many screens of rows the first commit draws, at the window's height. */
const FIRST_SCREENS = 2;

/** The least height of a row, in px: its first line's 24 px and the 4 px under it. A row is never
 *  shorter, so this many rows to a screen is the most there can be, and the first commit draws
 *  at least what fills the screens it is to fill. */
const LEAST_ROW_HEIGHT = 28;

/** How many rows one chunk draws: a few tens, which is about 50 ms of work on a phone, so a chunk
 *  is a short task. */
export const CHUNK_ROWS = 24;

/** How many rows the first commit draws where no landing asks for more: as many as fill
 *  `FIRST_SCREENS` of a window `windowHeight` px tall, each at its least height. */
export function firstRowCount(windowHeight: number): number {
  return Math.max(1, Math.ceil((FIRST_SCREENS * windowHeight) / LEAST_ROW_HEIGHT));
}

/** How many rows have to be drawn for a landing that brings the row at index `place` to the
 *  column's top once (`useGroupLanding`, a press on an index line): the row, and a first commit's
 *  worth of rows below it, which fill `FIRST_SCREENS` of the window. A page that ended under the
 *  row would stop the scroll there and leave the row lower down, where no later chunk moves it
 *  (Decisions' "yours" part stood 358 px down at 390 px on the views seed, dispatch://INFRA-6968). */
export function rowsForLanding(place: number, windowHeight: number): number {
  return place + firstRowCount(windowHeight);
}

/**
 * How many rows of `rows` have to be drawn for the first row of each node in `ids` to be drawn,
 * which is the rows up to and including the last of them: the row a landing address names, the
 * question the page opens on, the node a key or the Contents list is taking the reader to. An id
 * that no row draws asks for none, and neither does an undefined one.
 */
export function rowsThrough(
  rows: readonly DrawnRow[],
  ids: readonly (string | undefined)[]
): number {
  let through = 0;
  for (const id of ids) {
    if (id === undefined) continue;
    const at = rows.findIndex((row) => row.node.id === id);
    if (at !== -1 && at + 1 > through) through = at + 1;
  }
  return through;
}
