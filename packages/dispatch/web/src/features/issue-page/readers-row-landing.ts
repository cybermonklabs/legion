import { type RefObject, useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import {
  moveTheScroll,
  placeInView,
  putTheBoxAt,
  putThePageAtItsStart,
} from "../doc/readers-place";
import { focusOnDocument } from "../shell/roving";
import { FOOT_HEIGHT_PROPERTY } from "./identity-block";
import { abortOnReaderAct } from "./reader-acts";
import {
  currentEntryKey,
  groupOf,
  keepLandedRow,
  type ReaderPlace,
  type ReaderRow,
  type RowDrawing,
  recordedDrawing,
} from "./readers-row-record";
import { FAILED_READ_RETRY } from "./slots/failed-read-line";
import { useFollowing } from "./slots/following";
import { holdWhereItStands } from "./spec-filter/hold-where-it-stands";
import { focusAsOpening, QUIET_FOCUS_ATTRIBUTE, STAGE_VIEW_ATTRIBUTE } from "./tree-focus";

/**
 * Lands on the row the reader's history entry records (`readers-row-record.ts`'s `ReaderRow`), in
 * the next frame. Until then the landing is what `held` holds: a later landing, the reader's own
 * act, or a focus moved to a control outside the row ends it.
 *
 * The hold turns browser anchoring off before the focus moves. The focus is drawn synchronously,
 * so the row it left closes before this landing reads the row's place and moves the page. Reading
 * its top with the old row still open held it too low: each Back from Decisions' index or a
 * Contents entry added the old row's focused height (row B9).
 *
 * Where the entry records where the row stood (`ReaderPlace`), the page moves so the row's top is
 * the recorded top again, whatever changed above it while the reader was away - another session's
 * write or delete, a fold, the pane hidden, Details opened, the window resized - since the offset
 * the browser restores at Back is a number of pixels from before the page changed (the architect's
 * ruling, dispatch://INFRA-6968/comment/34642418-8cf1-488a-82f7-5cb18f5e8f18). A tall row whose
 * top the reader had above the screen goes back above it. The row is the drawing the reader had:
 * Verification draws a check under each statement it serves, and the record names the group of
 * the one they had. Where the page's scroll range cannot reach that top - the row stood near the
 * column's end and the page shrank, say - the browser stops the scroll at the end of the range,
 * which leaves the row as near to the recorded top as the range allows; and a row that move still
 * leaves wholly off the screen is brought to its nearest edge, so the row the focus lands on is
 * always on the screen (ruling 2's clause,
 * dispatch://INFRA-6968/comment/7417044e-4f0e-42e1-9153-03043005db6d). Then it stays where it
 * landed while the page grows.
 *
 * An entry a build before the place wrote keeps that build's rule: a row whose top stands on
 * screen stays there, and one whose top the band cuts, or that stands off screen, comes to the
 * column's top (`placeInView`). The drawing is the first whose top stands on screen where the
 * browser restored the scroll, else the first that stands there at all, else the first drawing.
 *
 * Where the reader had the page's very top (`ReaderRow.readerTop`), it gives that top back, with
 * the focus on the row and no hold, as `IssueTree.tsx`'s `landOnRow` does.
 */
export function landOnReadersRow(
  tree: HTMLElement,
  record: ReaderRow,
  held: RefObject<AbortController | undefined>
): AbortController {
  const key = currentEntryKey();
  return landInNextFrame(held, (from) => {
    if (!tree.isConnected) return;
    const drawn = [
      ...tree.querySelectorAll<HTMLElement>(
        `[data-node-id="${CSS.escape(record.readerRow)}"][role="treeitem"]`
      ),
    ];
    const place = record.readerPlace;
    const band = screenBand();
    const group = recordedDrawing(record).group;
    const had = group === undefined ? undefined : drawn.find((each) => groupOf(each) === group);
    const row =
      had ??
      drawn.find((each) => topOnScreen(each, band)) ??
      drawn.find((each) => standsOnScreen(each, band)) ??
      drawn[0];
    if (row === undefined) return;
    const now = document.activeElement;
    const opening = now?.hasAttribute(QUIET_FOCUS_ATTRIBUTE) === true && tree.contains(now);
    if (now !== from && !focusOnDocument() && now?.contains(row) !== true && !opening) return;
    if (record.readerTop === true) {
      flushSync(() => focusAsOpening(row));
      putTheBoxAt(null, 0);
      if (!standsOnScreen(row, screenBand())) placeInView(row, { block: "nearest" });
      keepLandedRow(row, key);
      return;
    }
    const readPlacement = holdWhereItStands(row, held);
    flushSync(() => focusAsOpening(row));
    if (place === undefined) {
      if (!topOnScreen(row, screenBand())) placeInView(row, { block: "start" });
    } else {
      moveTheScroll(row, row.getBoundingClientRect().top - place.top);
      if (!standsOnScreen(row, screenBand())) placeInView(row, { block: "nearest" });
    }
    readPlacement?.();
    keepLandedRow(row, key);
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

/** Which row the landing at one following of the address gives the reader, chosen once
 *  (`useStandingRow`): the record it was chosen for, and the record of the row chosen, or none
 *  where the view draws no row the record names. */
interface Standing {
  readonly following: string;
  readonly record: ReaderRow;
  readonly stands: ReaderRow | undefined;
}

/**
 * The row a view lands on for `record`, the row the entry of the reader's history records they had
 * there (`readers-row-record.ts`'s `recordedRowOf`): that row where the view draws it (`draws`),
 * else, where the record holds the row's place (`ReaderPlace`), the row now standing where it
 * stood - the first row after it in the view's order as the reader left it that the view still
 * draws, however many after it are gone, else the nearest such row before it (`standingAt`) - at
 * the recorded top, by its own drawing (the architect's ruling 2,
 * dispatch://INFRA-6968/comment/34642418-8cf1-488a-82f7-5cb18f5e8f18): the reader's row was
 * deleted, or a state filter put it out, while they were at the other entry. `draws` reads the
 * view's rows, not the page's, so a row in a chunk the view has not drawn yet stands too, and the
 * view draws through it to land. Undefined where the view draws none of them, and where there is
 * no `record`.
 *
 * A place's row is chosen once per following of the address, once every read the view's rows
 * come from has settled (`settled`), and the choice holds for that following: a live update that
 * then takes the row away lands the reader on no other row (decision 645). Before the reads
 * settle it is the record's own row where the view draws it, so the first commit draws through
 * it.
 *
 * Where the view draws no row of those the place holds - no row the reader left is left - the
 * page goes to the column's top and the view's opening focus, once per following, unless the
 * reader acted first (`acts`): the focus stays on no row of the other entry, off the screen.
 * Before a destination's first landing, or in a genuinely old stored entry, a record without a
 * place keeps the earlier rule: its row where the view draws it, else nothing.
 */
export function useStandingRow({
  acts,
  draws,
  record,
  settled,
  tree,
}: {
  /** The reader's acts since they followed the address (`StageSlot`'s `ReaderActsWatch`). */
  acts: RefObject<AbortController | undefined> | undefined;
  /** Whether the view draws a row of `drawing`, among the rows it lands on. */
  draws: (drawing: RowDrawing) => boolean;
  record: ReaderRow | undefined;
  /** Whether every read the view's rows come from has settled. */
  settled: boolean;
  /** The view's tree, in the stage (`STAGE_VIEW_ATTRIBUTE`). */
  tree: RefObject<HTMLElement | null>;
}): ReaderRow | undefined {
  const following = useFollowing();
  const [standing, setStanding] = useState<Standing | undefined>(undefined);
  const place = record?.readerPlace;
  const chosen =
    standing?.following === following && standing.record === record ? standing : undefined;
  if (record !== undefined && place !== undefined && settled && chosen === undefined) {
    const at = standingAt(place, draws);
    let stands = record;
    if (at !== undefined && at !== place.at) {
      stands = { ...record, readerPlace: { ...place, at }, readerRow: place.drawings[at].id };
    }
    setStanding({ following, record, stands: at === undefined ? undefined : stands });
  }
  const held = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => held.current?.abort(), []);
  const none = chosen !== undefined && chosen.stands === undefined;
  useEffect(() => {
    const container = tree.current;
    if (!none || container === null || acts?.current?.signal.aborted === true) return;
    landInNextFrame(held, (from) => {
      if (!container.isConnected) return;
      const stage = container.closest(`[${STAGE_VIEW_ATTRIBUTE}]`) ?? container;
      const now = document.activeElement;
      if (now !== from && !focusOnDocument() && !stage.contains(now)) return;
      putThePageAtItsStart();
      // The view's opening focus: its first row, where a load puts its tree's tab stop, else a
      // failed read's Retry, as the stage gives them (`slots/stage.tsx`'s `ViewStage`); with
      // neither, the focus leaves the view for the page's body, where a load leaves it.
      const opening =
        stage.querySelector<HTMLElement>('[role="tree"] [role="treeitem"]') ??
        stage.querySelector<HTMLElement>(FAILED_READ_RETRY);
      if (opening !== null) focusAsOpening(opening, { quiet: true });
      else if (now instanceof HTMLElement && stage.contains(now)) now.blur();
    });
  }, [acts, following, none, tree]);
  if (record === undefined) return undefined;
  if (chosen === undefined) return draws(recordedDrawing(record)) ? record : undefined;
  const stands = chosen.stands;
  return stands !== undefined && draws(recordedDrawing(stands)) ? stands : undefined;
}

/** Where in `place`'s drawings the row the view lands on for it stands: the reader's own where
 *  the view draws it (`draws`), else the first after it that the view draws, else the nearest
 *  before it that it draws; undefined where it draws none of them. */
function standingAt(
  place: ReaderPlace,
  draws: (drawing: RowDrawing) => boolean
): number | undefined {
  const { at, drawings } = place;
  for (let next = at; next < drawings.length; next += 1) {
    if (draws(drawings[next])) return next;
  }
  for (let next = at - 1; next >= 0; next -= 1) {
    if (draws(drawings[next])) return next;
  }
  return undefined;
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
