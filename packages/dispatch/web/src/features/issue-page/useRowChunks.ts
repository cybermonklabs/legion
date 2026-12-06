import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { usePaneShown, whileShown } from "./pane-shown";
import { CHUNK_ROWS, fillsFirstScreens, firstRowCount } from "./row-chunks";

/** The first chunk of a view whose rows are tall cards - a spec's statements, a decision's entry
 *  - which stand several screens high at most: eight of them already fill two screens, so the
 *  first commit draws that many and no more, where `CHUNK_ROWS` of them drew most of a chunk's
 *  worth for the reader to scroll past. */
export const TALL_ROWS_FIRST_CHUNK = 8;

/** How many of the outline's rows to draw (`useRowChunks`). */
export interface RowChunks {
  /** How many of the rows, from the first, to draw now: all of them once every row has been
   *  drawn (`pending`). */
  readonly count: number;
  /** Draws every row through the one at `index` now, before it returns, in the act that needs
   *  that row - a key that moves to a later row or to the end. A call from an event handler; a
   *  render that needs rows says so by `needed` instead. */
  readonly drawThrough: (index: number) => void;
  /** Whether chunks of rows are still to come. */
  readonly pending: boolean;
}

/**
 * How many of an outline's `total` rows to draw (`row-chunks.ts`): at a cold open the first rows
 * alone - as many as fill two screens, and every row up to the `needed`th, which the landing, the
 * focus and the reader's place find their row by - and then, each in a task of its own, one chunk
 * of rows more below those, until all are drawn. A tree draws its rows only through the count it
 * answers, so no row drawn earlier moves or is drawn again: the rows are a prefix of the list,
 * and a chunk adds the next rows to the end of it.
 *
 * The first commit draws one chunk of rows (`firstChunk`, `CHUNK_ROWS` where the caller gives
 * none) or the `needed`, and fills the two screens by measuring: before the first paint, in a
 * layout effect, the hook reads where the rows drawn end - the bottom of `holder`, the element
 * that holds them, in the viewport's coordinates - and while that is above the foot of the
 * second screen it draws `CHUNK_ROWS` more in the same layout phase, so the first paint holds
 * them. It never draws past `firstRowCount` rows: no row is shorter than the least height that
 * count is taken from, so that many fill the screens whatever the rows are, and it is all the
 * first commit draws where the document lays nothing out to measure. Rows that stand several
 * times that height - a spec's statements - end the second screen after a few chunks' worth at
 * most, and the rest wait for the chunks after the first paint. A view of such rows gives a
 * `firstChunk` below `CHUNK_ROWS` (`TALL_ROWS_FIRST_CHUNK`), so its first commit draws no more
 * of them than the first screens need.
 *
 * Every row is drawn once every row has been, and the count follows the list from then on: a
 * live update, a fold, a filter or a zoom draws its new list whole, as it always did, and never
 * starts over from the first rows. The list a tree is opened on draws in chunks, so a view
 * drawn in another's place does too (`IssueTree` mounts again).
 *
 * `needed` is the number of rows the render needs drawn - `rowsThrough` of the nodes a landing,
 * the opening, a request or a key names - and raises the count in the render that asks, so the
 * commit that draws such a row holds it, and the count never goes back down.
 *
 * In a Contents pane hidden under a view that draws none (`PaneShown`), it measures nothing and
 * schedules no chunk, and the hide itself draws nothing again: the list keeps the rows it holds,
 * and goes on from them as the pane shows (`whileShown`).
 */
export function useRowChunks(
  total: number,
  needed: number,
  holder: RefObject<HTMLElement | null>,
  firstChunk = CHUNK_ROWS
): RowChunks {
  const [limit, setLimit] = useState(() => Math.max(firstChunk, needed));
  const [done, setDone] = useState(false);
  if (!done && needed > limit) setLimit(needed);
  const wanted = Math.min(Math.max(limit, needed), total);
  if (!done && wanted >= total) setDone(true);
  const count = done ? total : wanted;
  // Where every row is drawn nothing is left to draw, whatever index asks.
  const drawn = useRef(Number.POSITIVE_INFINITY);
  drawn.current = done ? Number.POSITIVE_INFINITY : count;
  // The first commit fills the first screens before it is painted: a commit that ends short of
  // them, with rows to come and fewer than `firstRowCount` drawn, draws one chunk more, and a
  // state set in a layout effect is rendered and committed before the browser paints. It ends at
  // the first commit that fills them, that has no row to add or no element to measure, or that
  // has drawn what the window can hold of the least rows. Every commit after is a chunk's.
  const filling = useRef(true);
  const pane = usePaneShown();
  useLayoutEffect(() => {
    if (!filling.current) return;
    return whileShown(pane, () => {
      // Shown again after a commit that ended the filling.
      if (!filling.current) return;
      const element = holder.current;
      const bound = firstRowCount(window.innerHeight);
      if (
        done ||
        element === null ||
        count >= bound ||
        fillsFirstScreens(element.getBoundingClientRect().bottom, window.innerHeight)
      ) {
        filling.current = false;
        return;
      }
      setLimit(Math.min(count + CHUNK_ROWS, bound));
    });
  }, [count, done, holder, pane]);
  // The next chunk comes in a task of its own, once this count is on the page: the rows drawn
  // now and one chunk more.
  useEffect(() => {
    if (done) return;
    return whileShown(pane, () => {
      const next = window.setTimeout(() => setLimit(count + CHUNK_ROWS), 0);
      return () => window.clearTimeout(next);
    });
  }, [count, done, pane]);
  const drawThrough = useCallback((index: number) => {
    if (index < drawn.current) return;
    flushSync(() => setLimit((held) => Math.max(held, index + 1)));
  }, []);
  return { count, drawThrough, pending: !done };
}
