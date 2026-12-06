import type { RefObject } from "react";
import { flushSync } from "react-dom";

import { placeInView, putTheBoxAt } from "../doc/readers-place";
import { focusOnDocument } from "../shell/roving";
import { FOOT_HEIGHT_PROPERTY } from "./identity-block";
import { abortOnReaderAct } from "./reader-acts";
import { holdWhereItStands } from "./spec-filter/hold-where-it-stands";
import { focusAsOpening } from "./tree-focus";

/**
 * Lands on the row of node `id` that the reader's history entry records (`slots/body.tsx`'s
 * `ReaderRow`), in the next frame. Until then the landing is what `held` holds: a later landing,
 * the reader's own act, or a focus moved to a control outside the row ends it.
 *
 * The hold turns browser anchoring off before the focus moves. The focus is drawn synchronously,
 * so the row it left closes before this landing decides whether to place the reader's row and
 * reads its place again. Reading its top with the old row still open held it too low: each Back
 * from Decisions' index or a Contents entry added the old row's focused height (row B9).
 *
 * A row whose top stands on screen stays there. One whose top the band cuts, or that stands off
 * screen, comes to the column's top (`placeInView`), then stays there while the page grows. The
 * page's usual `bringOnScreen` would put it 8 px under the band and clear the heading line too,
 * leaving the row above it at the column's top instead of the row the reader had.
 *
 * Verification can draw one check under several statements. The drawing the reader had is the
 * first whose top stands on screen where the browser restored the scroll, else the first that
 * stands there at all, else the first drawing. `atTop` instead gives back the page's very top,
 * with the focus on the row and no hold, as `IssueTree.tsx`'s `landOnRow` does.
 */
export function landOnReadersRow(
  tree: HTMLElement,
  id: string,
  held: RefObject<AbortController | undefined>,
  atTop: boolean
): AbortController {
  return landInNextFrame(held, (from) => {
    if (!tree.isConnected) return;
    const drawn = [
      ...tree.querySelectorAll<HTMLElement>(`[data-node-id="${CSS.escape(id)}"][role="treeitem"]`),
    ];
    const band = screenBand();
    const row =
      drawn.find((each) => topOnScreen(each, band)) ??
      drawn.find((each) => standsOnScreen(each, band)) ??
      drawn[0];
    if (row === undefined) return;
    const now = document.activeElement;
    if (now !== from && !focusOnDocument() && now?.contains(row) !== true) return;
    if (atTop) {
      focusAsOpening(row);
      putTheBoxAt(null, 0);
      return;
    }
    const readPlacement = holdWhereItStands(row, held);
    flushSync(() => focusAsOpening(row));
    if (!topOnScreen(row, screenBand())) placeInView(row, { block: "start" });
    readPlacement?.();
  });
}

/** Starts a cancellable row landing and captures the focus it must not take from another
 *  control before its frame. The frame ends the landing before the caller starts its hold. */
export function landInNextFrame(
  held: RefObject<AbortController | undefined>,
  land: (from: Element | null) => void
): AbortController {
  held.current?.abort();
  const landing = abortOnReaderAct();
  held.current = landing;
  const from = document.activeElement;
  const frame = requestAnimationFrame(() => {
    landing.abort();
    land(from);
  });
  landing.signal.addEventListener("abort", () => cancelAnimationFrame(frame));
  return landing;
}

/** The screen between the page's scroll padding at its top and its published foot height. */
interface ScreenBand {
  readonly bottom: number;
  readonly top: number;
}

/** The screen's band as the page stands now. */
function screenBand(): ScreenBand {
  const published = getComputedStyle(document.documentElement);
  const foot = Number.parseFloat(published.getPropertyValue(FOOT_HEIGHT_PROPERTY)) || 0;
  return {
    bottom: window.innerHeight - foot,
    top: Number.parseFloat(published.scrollPaddingTop) || 0,
  };
}

/** Whether the top of `row` stands in the screen's `band`. */
function topOnScreen(row: HTMLElement, band: ScreenBand): boolean {
  const { top } = row.getBoundingClientRect();
  return top >= band.top && top < band.bottom;
}

/** Whether any of `row` stands in the screen's `band`. */
function standsOnScreen(row: HTMLElement, band: ScreenBand): boolean {
  const { bottom, top } = row.getBoundingClientRect();
  return bottom > band.top && top < band.bottom;
}
