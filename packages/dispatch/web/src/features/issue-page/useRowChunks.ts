import { useCallback, useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { CHUNK_ROWS, firstRowCount } from "./row-chunks";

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
 * Every row is drawn once every row has been, and the count follows the list from then on: a
 * live update, a fold, a filter or a zoom draws its new list whole, as it always did, and never
 * starts over from the first rows. The list a tree is opened on draws in chunks, so a view
 * drawn in another's place does too (`IssueTree` mounts again).
 *
 * `needed` is the number of rows the render needs drawn - `rowsThrough` of the nodes a landing,
 * the opening, a request or a key names - and raises the count in the render that asks, so the
 * commit that draws such a row holds it, and the count never goes back down.
 */
export function useRowChunks(total: number, needed: number): RowChunks {
  const [limit, setLimit] = useState(() => Math.max(firstRowCount(window.innerHeight), needed));
  const [done, setDone] = useState(false);
  if (!done && needed > limit) setLimit(needed);
  const wanted = Math.min(Math.max(limit, needed), total);
  if (!done && wanted >= total) setDone(true);
  const count = done ? total : wanted;
  // Where every row is drawn nothing is left to draw, whatever index asks.
  const drawn = useRef(Number.POSITIVE_INFINITY);
  drawn.current = done ? Number.POSITIVE_INFINITY : count;
  // The next chunk comes in a task of its own, once this count is on the page: the rows drawn
  // now and one chunk more.
  useEffect(() => {
    if (done) return;
    const next = window.setTimeout(() => setLimit(count + CHUNK_ROWS), 0);
    return () => window.clearTimeout(next);
  }, [count, done]);
  const drawThrough = useCallback((index: number) => {
    if (index < drawn.current) return;
    flushSync(() => setLimit((held) => Math.max(held, index + 1)));
  }, []);
  return { count, drawThrough, pending: !done };
}
