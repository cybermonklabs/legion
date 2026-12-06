import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";

import { placeInView, putTheBoxAt } from "../../doc/readers-place";
import { focusOnDocument } from "../../shell/roving";
import { landOnRow } from "../IssueTree";
import { FOOT_HEIGHT_PROPERTY } from "../identity-block";
import { abortOnReaderAct, followingOf } from "../reader-acts";
import type { ReaderRow } from "../slots/body";
import { useFollowing } from "../slots/following";
import { focusAsOpening } from "../tree-focus";
import { holdWhereItStands } from "./hold-where-it-stands";

/**
 * Puts the focus on the item of `tree` that draws node `id`, the node the address names, once
 * per following of the address (R19), as the outline lands on one (`IssueTree.tsx`'s
 * `landOnRow`): the focus comes in the next frame and brings the item on screen, and the hold
 * keeps it there, until the reader acts, while the page grows around it. It is the landing of the
 * Spec view and of the Verification view, and each view with an index lands by it on the row the
 * reader had (`readerRow`).
 *
 * Coming back to an entry of their history that records the row the reader had there
 * (`slots/body.tsx`'s `ReaderRow`) - Back from a press of a Contents entry or of a line of the
 * view's index, which recorded it on the entry the press left (`slots/contents.tsx`'s
 * `writeEntry`), and Forward to the entry such a press wrote - the view gives that row as `id`,
 * where it draws it, in place of the node or the group the address names, as the outline lands
 * on it (`slots/body.tsx`'s `BodySlot`), and the landing gives the reader that row and the place
 * they had there (`landOnReadersRow`) rather than bringing the row on screen. Without it, Back
 * from a line of Spec's index put the page back where the reader had it and left the focus on
 * the statement the press had landed on, 7,837 px above the screen at 390 px (check
 * `c-contents-back`, row B6).
 *
 * A view gives `id` only once every read the page's tree is built from has settled
 * (`readsSettled`), for one reason the hold and the reader's acts do not cover: until then the
 * stage may still draw the outline in the view's place. The view tells the stage whether it draws
 * the node only once those reads have settled (`onAddressDrawn`, `useTellsAddressDrawn`), and a
 * read the view draws no line of its own for that stands refused then - the comments', the
 * messages' - makes the stage take the view off the page and draw the outline, which lands on the
 * node itself. A landing before that would move the focus and the page to an item the stage then
 * takes away, and the outline's landing would move them again.
 *
 * The item is not on the page until the reads that hold it have answered, so this looks again
 * each time the view draws other rows (`drawn`), and waits while it draws none; the address is
 * taken only once its item is found. The reader's first act since they followed the address ends
 * the landing (`acts`), as it ends the outline's: a reader who acted before the reads settled - a
 * key, a turn of the wheel, a press on another control, while the stage held the focus on the
 * view's tab stop - keeps the focus where they put it and the page where they had it, and the
 * landing does nothing to the page: no focus, no scroll, no hold. The acts are watched from the
 * following's start and not the landing's, since a read that answered late would otherwise pull
 * them back to the address's item. The landing is keyed on the following and the node, as the
 * outline's is: a link to the node the reader moved away from, followed again, lands again, and
 * the rows drawn again at the same following land nowhere again. A following that lands on no
 * row - an entry whose address names a group, which the view lands on by `useGroupLanding` - is
 * kept as taken too, with no row, as that landing keeps one with no group: Back and Forward come
 * back to an entry under the following it had then (`useFollowing` reads the entry's key), so a
 * landing keyed on that following alone found the row taken at the second Back of Back, Forward
 * and Back from a line of Decisions' index, and left the focus on the part's first row that
 * Forward had focused, 21,279 px above the screen (row B8 of `c-contents-back`).
 *
 * Answers what holds the landing and then the item it landed on (`landOnRow`'s `held`), which a
 * hold the view starts of its own takes the place of, so one item is held at a time. The view
 * leaving the page ends it.
 */
export function useAddressLanding({
  acts,
  drawn,
  id,
  readerRow,
  tree,
}: {
  /** The reader's acts since they followed the address: a controller their first act aborts
   *  (`StageSlot`'s `ReaderActsWatch`). None where the view is drawn without the stage, which
   *  then lands as where the reader made no act. */
  acts: RefObject<AbortController | undefined> | undefined;
  /** The ids of the rows the view draws, joined by spaces, and empty while it draws none: a
   *  string, which compares by value, so the landing looks again only when the rows change. */
  drawn: string;
  /** The node the view lands on, once it may: the row the entry of the reader's history records
   *  they had (`readerRow`), where the view draws it, else the node the address names; undefined
   *  until then. */
  id: string | undefined;
  /** What the entry of the reader's history records of the row they had there, where the view
   *  draws that row (`slots/body.tsx`'s `recordedRowOf`): where `id` is that row, the landing
   *  gives the reader the row and their place back (`landOnReadersRow`). */
  readerRow?: ReaderRow | undefined;
  tree: RefObject<HTMLElement | null>;
}): RefObject<AbortController | undefined> {
  const { following, held, taken } = useLandingKeep();
  // Where `id` is the row the entry records, whether the reader had the page's very top there;
  // undefined where `id` is the node the address names.
  const hadTop =
    readerRow !== undefined && readerRow.readerRow === id
      ? readerRow.readerTop === true
      : undefined;
  useEffect(() => {
    const due = dueLanding(taken, following, id, drawn);
    if (due === undefined) return;
    const container = tree.current;
    const item = treeItemOf(container, due.id);
    if (container === null || item === null) return;
    taken.current = due.key;
    // The landing ends as it starts: the reader has acted since the following, and the page
    // stays as they left it.
    if (acts?.current?.signal.aborted === true) return;
    if (hadTop === undefined) landOnRow(item, held);
    else landOnReadersRow(container, due.id, held, hadTop);
  }, [acts, drawn, following, hadTop, id, tree]);
  return held;
}

/**
 * Lands the reader on the row of node `id` in `tree` that the entry of their history records
 * they had there (`slots/body.tsx`'s `ReaderRow`), in the next frame, on the terms `landOnRow`
 * lands on the row an address names: until the frame the landing is what `held` holds, so a
 * later landing or the reader's own act ends it, and a focus moved before the frame to a control
 * that does not hold the row stays there. In the frame the row takes the focus as a view's
 * opening focus does (`focusAsOpening`), which it does not place itself on screen for, and the
 * page keeps the place the reader had. A row whose top stands on the screen (`topOnScreen`) -
 * the row the focus was last on, where it stood there as the reader left the entry - stays where
 * it stands. A row whose top the band at the screen's top cuts, as the row at the column's top -
 * the reader's place - mostly is, or that stands off the screen, comes to the column's top, its
 * top at the view row's foot (`placeInView`), where it is still the row at the column's top.
 * Placed by the page's one rule (`bringOnScreen`), as a node the address names is, that row would
 * stand 8 px under the band, under the heading line too where it heads no group, and the row
 * above it would then be the row at the column's top: Back would give the reader the place of a
 * row above theirs. The row is then held where it stands while the page grows
 * (`holdWhereItStands`), until the reader's act or the focus leaving it.
 *
 * Most rows are drawn once. A check of the Verification view that serves several statements is
 * drawn whole under one and as a line under each other, all under its one node id, which is all
 * the entry records; the drawing the reader had is the one on the screen where the browser put
 * the page back: the first whose top stands there, else the first that stands there at all, else
 * the first, the one `treeItemOf` finds.
 *
 * `atTop` is a reader who had the page's very top there: the page goes back to its top with the
 * focus on the row, which is neither placed nor held, as `landOnRow` lands such a reader.
 */
function landOnReadersRow(
  tree: HTMLElement,
  id: string,
  held: RefObject<AbortController | undefined>,
  atTop: boolean
): void {
  held.current?.abort();
  const landing = abortOnReaderAct();
  held.current = landing;
  const from = document.activeElement;
  const frame = requestAnimationFrame(() => {
    landing.abort();
    if (!tree.isConnected) return;
    const drawn = [
      ...tree.querySelectorAll<HTMLElement>(`[data-node-id="${CSS.escape(id)}"][role="treeitem"]`),
    ];
    const band = screenBand();
    const placed = drawn.find((each) => topOnScreen(each, band));
    const row = placed ?? drawn.find((each) => standsOnScreen(each, band)) ?? drawn[0];
    if (row === undefined) return;
    const now = document.activeElement;
    if (now !== from && !focusOnDocument() && now?.contains(row) !== true) return;
    if (atTop) {
      focusAsOpening(row);
      putTheBoxAt(null, 0);
      return;
    }
    if (placed === undefined) placeInView(row, { block: "start" });
    focusAsOpening(row);
    holdWhereItStands(row, held);
  });
  landing.signal.addEventListener("abort", () => cancelAnimationFrame(frame));
}

/** What of the screen a row stands on there: from what stays at the screen's top, the page's
 *  `scroll-padding-top`, which `placeInView` places under, to the box at its foot, by the height
 *  the page publishes for that box (`FOOT_HEIGHT_PROPERTY`). */
interface ScreenBand {
  readonly bottom: number;
  readonly top: number;
}

/** The screen's band (`ScreenBand`) as the page stands now. */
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

/**
 * Whether the reader has acted since they followed the address (`following`), as read during a
 * render from the controller the stage hands the view (`acts`, `StageSlot`'s `ReaderActsWatch`).
 *
 * The stage starts each following's controller as that following's first commit is laid out, after
 * its render, which still reads the last following's controller; this hook notes its following as
 * each of its commits is laid out, after the stage. So a render of a following the view has not
 * committed in yet reads `acted: false` - the reader cannot have acted in it yet - unless the
 * controller it reads was started for that following (`followingOf`), which a view mounted after
 * the following's first commit finds.
 */
export function useAddressActed(acts: RefObject<AbortController | undefined> | undefined): {
  readonly acted: boolean;
  readonly following: string;
} {
  const following = useFollowing();
  const committed = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    committed.current = following;
  }, [following]);
  const controller = acts?.current;
  // A view that mounts after its following's first commit - the page's first frame held it back
  // (`slots/first-frame.ts`) - has committed in no following yet, yet the controller it finds was
  // started for this one (`reader-acts.ts`'s `followingOf`), and says whether the reader acted.
  const own = committed.current === following || followingOf(controller) === following;
  return {
    acted: own && controller?.signal.aborted === true,
    following,
  };
}

/** The item of `tree` that draws node `id` - a statement, a decision cell, a row of the
 *  Verification view - or null where none does: the first, where several do. */
export function treeItemOf(tree: HTMLElement | null, id: string): HTMLElement | null {
  return (
    tree?.querySelector<HTMLElement>(`[data-node-id="${CSS.escape(id)}"][role="treeitem"]`) ?? null
  );
}

/** A group's first row, which landing on the group puts the focus on. */
const GROUP_ROW = "[data-node-row]";

/**
 * Brings `group`, a group of a view - a part of Decisions, a Verification statement's group or the
 * checks that serve no statement, a statement's row under Spec - to the top of the column: its top
 * at the view row's foot (`placeInView`, under the page's `scroll-padding-top`), where the heading
 * line under the row names it (`heading-line.tsx`'s `headingAt`). Its first row takes the focus as
 * a view's opening focus does (`focusAsOpening`), which the row does not place itself on screen
 * for: placed by the page's one rule, which clears the heading line as well, the row stood whole
 * under the line and the group under the view row, so the line named the group before it.
 * Answers whether a row took the focus.
 */
export function landOnGroup(group: HTMLElement): boolean {
  placeInView(group, { block: "start" });
  const row = group.matches(GROUP_ROW) ? group : group.querySelector<HTMLElement>(GROUP_ROW);
  if (row === null) return false;
  focusAsOpening(row);
  return true;
}

/**
 * Lands the view on the group its address names by a fixed fragment (`IssueAddress.group`), once
 * per following of the address, in the next frame, as the landing of a node does (`landOnRow`):
 * a cold load of the address, a copy of it in a new tab, and the browser's Back and Forward to an
 * entry a press of the view's index or a part's link in its header wrote. A group is no node, so
 * the stage swaps nothing for the outline over it, and the view lands on it alone. Where the
 * entry records a row the reader had that the view draws, the view gives no `id`: it lands on
 * that row instead (`useAddressLanding`'s `readerRow`).
 *
 * The group is not on the page until the reads that hold it have answered, so this looks again
 * each time the view draws other rows (`drawn`, as `useAddressLanding` reads it) and waits while
 * it draws none; `id` is given only once every read of the page's tree has settled, since the
 * groups above this one may still grow until then. The reader's first act since they followed the
 * address ends the landing (`acts`), as it ends a node's: a reader who acted keeps the page where
 * they put it.
 *
 * A following that lands on no group - the view's own address, or an entry whose recorded row the
 * view lands on instead - is kept as taken too, with no group, so a group is landed on again when
 * the reader comes back to its entry: Back and Forward come back to the entry the press wrote
 * under the following it had then (`useFollowing` reads the entry's key), and a landing keyed on
 * that following alone would find it taken and leave the focus on the row Back gave the reader
 * (rows B4 and B5 of `c-contents-back`).
 */
export function useGroupLanding({
  acts,
  drawn,
  id,
  tree,
}: {
  acts: RefObject<AbortController | undefined> | undefined;
  /** The ids of the rows the view draws, joined by spaces, and empty while it draws none. */
  drawn: string;
  /** The id of the group the address names (`data-group`), once the view may land on it. */
  id: string | undefined;
  tree: RefObject<HTMLElement | null>;
}): void {
  const { following, held, taken } = useLandingKeep();
  useEffect(() => {
    const due = dueLanding(taken, following, id, drawn);
    if (due === undefined) return;
    const group = tree.current?.querySelector<HTMLElement>(`[data-group="${CSS.escape(due.id)}"]`);
    if (group === null || group === undefined) return;
    taken.current = due.key;
    if (acts?.current?.signal.aborted === true) return;
    held.current?.abort();
    const landing = abortOnReaderAct();
    held.current = landing;
    const frame = requestAnimationFrame(() => {
      landing.abort();
      if (!group.isConnected || !landOnGroup(group)) return;
      // The group's first row is held where it stands while the page changes around it, as the
      // row the reader had is (`landOnReadersRow`): unheld, at Forward after Back from Decisions'
      // index the group stood 109 px above the column's top once the page had settled (row B4 of
      // `c-contents-back`).
      const row = group.matches(GROUP_ROW) ? group : group.querySelector<HTMLElement>(GROUP_ROW);
      if (row !== null) holdWhereItStands(row, held);
    });
    landing.signal.addEventListener("abort", () => cancelAnimationFrame(frame));
  }, [acts, drawn, following, id, tree]);
}

/**
 * What a landing keeps across the renders of its view, which `useAddressLanding` and
 * `useGroupLanding` share: the hold of what it landed on (`held`), which the view leaving the page
 * ends; the following of the address (`useFollowing`); and the key of the landing it took last
 * (`taken`), which `dueLanding` reads and writes.
 */
function useLandingKeep(): {
  readonly following: string;
  readonly held: RefObject<AbortController | undefined>;
  readonly taken: RefObject<string | undefined>;
} {
  const held = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => held.current?.abort(), []);
  const following = useFollowing();
  const taken = useRef<string | undefined>(undefined);
  return { following, held, taken };
}

/**
 * The landing on `id` under `following` that is still to be taken, by the rule both landings are
 * keyed by: its id, and its key, `${following}:${id}`, which the landing writes to `taken` once it
 * finds what it lands on. Where it has nothing to land on - no `id`, or no row drawn (`drawn`
 * empty) - the following is kept as taken with no target, `${following}:`, unless a landing under
 * it was taken already, and there is none; there is none too where `taken` holds this landing.
 */
function dueLanding(
  taken: RefObject<string | undefined>,
  following: string,
  id: string | undefined,
  drawn: string
): { readonly id: string; readonly key: string } | undefined {
  if (id === undefined || drawn === "") {
    if (taken.current?.startsWith(`${following}:`) !== true) taken.current = `${following}:`;
    return undefined;
  }
  const key = `${following}:${id}`;
  return taken.current === key ? undefined : { id, key };
}
