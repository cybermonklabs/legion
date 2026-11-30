import { type RefObject, useCallback, useEffect, useRef } from "react";

import { everyRowDrawn, onRowsDrawnChange } from "./drawn-in-slices";

/**
 * The outline's height, held through a fold while rows below are still to come (R3).
 *
 * During the load the outline is drawn in slices (`drawn-in-slices.ts`), so a reader who scrolls
 * to the end of what is drawn stands at the end of the document. A fold there takes the folded
 * row's children out and makes the document shorter, and the browser pulls the window up by that
 * much: every row in view moves down. When the next slice then drew the rows below, every row in
 * view moved back up by the same amount, in no act of the reader's (161 px at 390 px on the
 * seed). So a fold made while rows are still to come keeps the outline as tall as it stood: the
 * space the folded rows leave stays under the last drawn row, the window is not pulled up, and the
 * rows the next slices draw fill that space with nothing in view moving.
 *
 * The held height is let go only when the drawn rows reach it, read as the browser lays them out
 * (a `ResizeObserver` of the rows), where letting it go changes no box. Where the whole outline
 * ends shorter than the height held, the space under its last row stays until the reader's next
 * scroll or act (`LET_GO_ON`), so that no letting-go moves a row in view without an act. A fold
 * once every row is drawn holds nothing: no slice is left to move the rows back.
 */

/** What lets go of a height the whole outline ended short of: the reader's scroll by the wheel or
 *  the keys, a key, and the end of a press or a touch - its end and not its start, since a height
 *  let go at a press's start would move the rows under the press before it ends, and the press
 *  would end on another row, as the misdirected presses this hold ends did. */
const LET_GO_ON = ["keydown", "wheel", "pointerup", "touchend"] as const;

/** One outline's hold: `fold` before a fold's commit, and `stop` as the outline leaves the page. */
export interface FoldHeightHold {
  /** Holds the outline's height as it stands now, before a fold's commit takes its rows out,
   *  where rows are still to come; else nothing. */
  readonly fold: () => void;
  /** Lets go of the height held and of everything the hold listens to. */
  readonly stop: () => void;
}

/**
 * The hold of the outline `outline`, whose rows stand in `rows`, one of its children: the outline
 * is held as tall as it stood (`min-height`), and the drawn rows reach that height once its last
 * child's foot stands that far below its top.
 */
export function foldHeightHold(outline: HTMLElement, rows: HTMLElement): FoldHeightHold {
  let held: number | undefined;
  let rowsSeen: ResizeObserver | undefined;
  let stopWatching: (() => void) | undefined;
  let acts: AbortController | undefined;
  const letGo = (): void => {
    held = undefined;
    outline.style.minHeight = "";
    rowsSeen?.disconnect();
    rowsSeen = undefined;
    stopWatching?.();
    stopWatching = undefined;
    acts?.abort();
    acts = undefined;
  };
  // Read where the browser has laid the rows out: in a `ResizeObserver`'s callback, after the
  // frame's layout and before its paint.
  const check = (): void => {
    if (held === undefined) return;
    const top = outline.getBoundingClientRect().top;
    const foot = (outline.lastElementChild ?? rows).getBoundingClientRect().bottom;
    if (foot - top >= held) {
      letGo();
      return;
    }
    if (!everyRowDrawn() || acts !== undefined) return;
    acts = new AbortController();
    for (const type of LET_GO_ON) {
      window.addEventListener(type, letGo, { capture: true, passive: true, signal: acts.signal });
    }
  };
  return {
    fold: () => {
      if (everyRowDrawn()) return;
      // Read before the fold's commit, so it reads the layout the reader sees and none of the
      // fold's: no row's box, and nothing the browser has not laid out already unless a slice
      // drew since the last frame.
      held = outline.getBoundingClientRect().height;
      outline.style.minHeight = `${held}px`;
      // Rows are still to come, so a height left at an act waits again for them.
      acts?.abort();
      acts = undefined;
      if (rowsSeen === undefined) {
        rowsSeen = new ResizeObserver(check);
        rowsSeen.observe(rows);
      }
      // The rows still to come may all be drawn with no change of the rows' size: observed anew,
      // they are read at the next frame however they stand.
      stopWatching ??= onRowsDrawnChange(() => {
        rowsSeen?.unobserve(rows);
        rowsSeen?.observe(rows);
      });
    },
    stop: letGo,
  };
}

/** The tree's fold hold (`foldHeightHold`) of the outline `outline` and its rows `rows`: what a fold
 *  calls before its commit, one function for the outline's life, which makes the hold once both
 *  are drawn and lets it go as they leave the page. */
export function useFoldHeightHold(
  outline: RefObject<HTMLElement | null>,
  rows: RefObject<HTMLElement | null>
): () => void {
  const hold = useRef<{ readonly at: HTMLElement; readonly hold: FoldHeightHold } | undefined>(
    undefined
  );
  useEffect(
    () => () => {
      hold.current?.hold.stop();
      hold.current = undefined;
    },
    []
  );
  return useCallback(() => {
    const box = outline.current;
    const drawn = rows.current;
    if (box === null || drawn === null) return;
    if (hold.current?.at !== box) {
      hold.current?.hold.stop();
      hold.current = { at: box, hold: foldHeightHold(box, drawn) };
    }
    hold.current.hold.fold();
  }, [outline, rows]);
}
