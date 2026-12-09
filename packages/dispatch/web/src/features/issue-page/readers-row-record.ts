import { useCallback, useEffect, useLayoutEffect } from "react";
import { createPath, type NavigateOptions, useLocation, useNavigate } from "react-router-dom";

import { keepInEntry } from "../../lib/page-address";
import { whereTheReaderIs } from "../doc/readers-place";
import { useLastFocusedRow } from "./focused-node";
import { FOOT_HEIGHT_PROPERTY, IDENTITY_HEIGHT_PROPERTY } from "./identity-block";
import { publishedValue } from "./published-value";
import { abortOnReaderAct } from "./reader-acts";
import {
  readerPlaceNode,
  readerPlaceNodeOnScreen,
  subscribeReaderPlaceNode,
} from "./reader-place-node";
import { VIEW_ROW } from "./tree-focus";

/**
 * What an entry of the reader's history records of the row they had there, and how the page
 * keeps that record current while they stand at the entry (design part 3.3; the architect's
 * ruling, dispatch://INFRA-6968/comment/34642418-8cf1-488a-82f7-5cb18f5e8f18). A press of a
 * Contents entry, a view control or a link records it on the entry it leaves (`useWriteEntry`),
 * and Back to that entry lands the row where the record says (`readers-row-landing.ts`). A
 * module of its own, apart from the landing, so the stage, the Contents slot, the outline and
 * each view read one record and none of them imports another.
 *
 * The record is the reader's row by its drawing (`ReaderPlace`): its node, the group the view
 * draws it in, where a check of the Verification view is drawn under each statement it serves,
 * and its top on the screen, since the offset the browser restores at Back is a number of pixels
 * from before the page changed above the row. It holds the row among every row of the view, in
 * the view's order as the reader left it (`ReaderPlace.drawings`), which the view offers whether
 * it has drawn them yet or not (`useOfferDrawings`): so a row gone by Back - deleted, or out of a
 * state filter - is still known by its place, however many rows went with it, and the first row
 * after it that the view still draws lands instead, else the nearest before it. The record costs
 * the history one id, and the group where the view has one, for each row of the view; each write
 * replaces it, so it never grows past the view.
 *
 * The place the reader left is the place they left last (ruling 1): every completed landing
 * records its row, and each end of a scroll and each move of the focus writes it again once
 * they have acted (`useKeepReadersRow`), into the entry in place, its router key kept
 * (`keepInEntry`). Never at `popstate`, which comes once the browser stands on the next entry.
 */

/** One drawing of a node's row in the view: its node, and the group the view draws it in
 *  (`[data-group]`: a Verification statement's group or the checks that serve none, a part of
 *  Decisions), absent where the view draws it in none. */
export interface RowDrawing {
  readonly group?: string;
  readonly id: string;
}

/** Where the reader's row stood at landing or as they left the entry: absent from an entry a
 *  build before it wrote, and from a new destination until its landing completes. */
export interface ReaderPlace {
  /** The place of the reader's own drawing in `drawings`. */
  readonly at: number;
  /** Every drawing of the view, in the view's order as the reader left it, the reader's own at
   *  `at`: those the view had drawn and those still to come in its chunks alike
   *  (`useOfferDrawings`). */
  readonly drawings: readonly RowDrawing[];
  /** The row's top on the screen, in CSS px from the window's top: under 0 for a row taller than
   *  the screen whose top the reader had above it. */
  readonly top: number;
}

/** What a choice of a Contents entry or a press of a line of a view's index records on an entry
 *  of the reader's history, beside what the entry's state already holds: the node id of the row
 *  the reader had there, which the outline (`slots/body.tsx`'s `BodySlot`) and each view with an
 *  index (`spec-filter/address-landing.ts`'s `useAddressLanding`) land on when the reader comes
 *  back to the entry; whether they had the page's very top there, scrolled 0 px, which is then
 *  theirs and not the row's place, so the landing gives the top back and focuses the row where it
 *  stands; and where the row stood (`readerPlace`). A new destination first records the node it
 *  names, then its completed landing adds the place, even if the reader leaves by native Back. */
export interface ReaderRow {
  readonly readerPlace?: ReaderPlace;
  readonly readerRow: string;
  readonly readerTop?: boolean;
}

/** What the history states read so far record, by the state itself, which the router hands every
 *  render of one entry alike: so each reader of one entry reads one record, and a hook keyed on it
 *  runs again only when the entry or its state is another. `null` where a state records none. */
const RECORDS = new WeakMap<object, ReaderRow | null>();

/** What the history state `state` records of the row the reader had (`ReaderRow`), or undefined
 *  where it records no row. A place that is not whole is no place, so the landing reads the entry
 *  as one a build before it wrote. The one reader of the record. */
export function recordedRowOf(state: unknown): ReaderRow | undefined {
  if (typeof state !== "object" || state === null) return undefined;
  const read = RECORDS.get(state);
  if (read !== undefined) return read ?? undefined;
  const readerRow: unknown = Reflect.get(state, "readerRow");
  const place =
    typeof readerRow === "string"
      ? placeOf(Reflect.get(state, "readerPlace"), readerRow)
      : undefined;
  const record =
    typeof readerRow === "string"
      ? {
          ...(place === undefined ? {} : { readerPlace: place }),
          readerRow,
          readerTop: Reflect.get(state, "readerTop") === true,
        }
      : undefined;
  RECORDS.set(state, record ?? null);
  return record;
}

/** The place `value` records of the row of node `row` (`ReaderPlace`), or undefined where it is
 *  none: no top, a list of drawings that is not whole, or a place in it that holds no drawing of
 *  `row`. */
function placeOf(value: unknown, row: string): ReaderPlace | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const top: unknown = Reflect.get(value, "top");
  const at: unknown = Reflect.get(value, "at");
  const drawings = drawingsIn(Reflect.get(value, "drawings"));
  if (typeof top !== "number" || !Number.isFinite(top) || drawings === undefined) return undefined;
  if (typeof at !== "number" || drawings[at]?.id !== row) return undefined;
  return { at, drawings, top };
}

/** The drawings the list `value` records (`ReaderPlace.drawings`), or undefined where it is no
 *  list or holds anything but a drawing: one left out would move every row after it. */
function drawingsIn(value: unknown): RowDrawing[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const drawings: RowDrawing[] = [];
  for (const one of value as readonly unknown[]) {
    if (typeof one !== "object" || one === null) return undefined;
    const id: unknown = Reflect.get(one, "id");
    const group: unknown = Reflect.get(one, "group");
    if (typeof id !== "string" || (group !== undefined && typeof group !== "string")) {
      return undefined;
    }
    drawings.push(group === undefined ? { id } : { group, id });
  }
  return drawings;
}

/** The drawing `record` names: its row, in the group its place records. A place holds a drawing
 *  of its row at `at`, as `recordedRowOf` reads it and `useStandingRow` moves it. */
export function recordedDrawing(record: ReaderRow): RowDrawing {
  const place = record.readerPlace;
  return place === undefined ? { id: record.readerRow } : place.drawings[place.at];
}

/** The group the view draws `row` in (`RowDrawing.group`), or undefined where it is in none. */
export function groupOf(row: Element): string | undefined {
  return row.closest("[data-group]")?.getAttribute("data-group") ?? undefined;
}

/** `row` as a drawing (`RowDrawing`), or undefined where it carries no node id. */
function drawingOf(row: HTMLElement): RowDrawing | undefined {
  const id = row.dataset.nodeId;
  if (id === undefined) return undefined;
  const group = groupOf(row);
  return group === undefined ? { id } : { group, id };
}

/** The drawings the view the stage draws now offers (`useOfferDrawings`), which every reader of
 *  the record shares; undefined while no view offers any. */
const offered = publishedValue<readonly RowDrawing[]>();

/**
 * Offers `drawings`, every row of the view the caller draws, in the view's order, as the drawings
 * the record of the reader's row is read from (`readersRowNow`), for as long as the caller is
 * mounted, and nothing while `drawings` is undefined. The rows the view has not drawn yet - its
 * chunks still to come (`row-chunks.ts`) - are among them, so the record holds the view's whole
 * order whatever the page holds. Each drawing's group is the one the view draws it in
 * (`[data-group]`, as `groupOf` reads it off the row), so the row the focus is on is found among
 * them by its drawing. `drawings` is held by identity, so the caller memoises it. The outline
 * (`slots/body.tsx`'s `BodySlot`) and each view that lands on the record offer theirs; under a
 * view that offers none a press records the row alone, and Back lands on it by the rule before
 * the place.
 */
export function useOfferDrawings(drawings: readonly RowDrawing[] | undefined): void {
  useLayoutEffect(() => {
    if (drawings === undefined) return;
    offered.publish(drawings);
    return () => {
      if (offered.current() === drawings) offered.publish(undefined);
    };
  }, [drawings]);
}

/**
 * What an entry records of the row the reader has now (`ReaderRow`), as they leave it or stand at
 * it: the row of the view the focus was last in (`last`, `focused-node.tsx`'s
 * `useLastFocusedRow`), where it stands on the screen; else the reader's place, the row at the
 * column's top (`reader-place-node.ts`'s `readerPlaceNode`); else that focused row wherever it stands.
 * A focus the reader scrolled away from is no row they had: the page's opening focuses its first
 * row, and Back from a place 2,048 to 5,400 px down went to that first row. Undefined where the
 * view draws no such row.
 *
 * The row's place (`ReaderPlace`) is its top and the view's drawings, which the view offers
 * (`useOfferDrawings`), with the row among them; where the view offers none that holds it, the
 * record holds no place, and says so (`readerPlace` undefined) so a write of it takes the place
 * of one an earlier write left on the entry.
 */
export function readersRowNow(last: HTMLElement | null): ReaderRow | undefined {
  const focused = last === null ? undefined : drawingNow(last);
  const row =
    (focused !== undefined && standsOnScreen(focused) ? focused : undefined) ??
    placeDrawing() ??
    focused;
  const drawing = row === undefined ? undefined : drawingOf(row);
  if (row === undefined || drawing === undefined) return undefined;
  const drawings = offered.current() ?? [];
  const at = drawings.findIndex((one) => one.id === drawing.id && one.group === drawing.group);
  return {
    readerPlace: at === -1 ? undefined : { at, drawings, top: row.getBoundingClientRect().top },
    readerRow: drawing.id,
    readerTop: whereTheReaderIs(null) === 0,
  };
}

/** The view's drawings of node `id` (`VIEW_ROW`), in the view's order. */
function drawingsOfNode(id: string): HTMLElement[] {
  return [
    ...document.querySelectorAll<HTMLElement>(`${VIEW_ROW}[data-node-id="${CSS.escape(id)}"]`),
  ];
}

/** `last` where it is still on the page, else the drawing of its node in its group that the view
 *  draws now, as a read that answered drew the row again: undefined where none is. */
function drawingNow(last: HTMLElement): HTMLElement | undefined {
  if (last.isConnected) return last;
  const id = last.dataset.nodeId;
  if (id === undefined) return undefined;
  const group = groupOf(last);
  const drawn = drawingsOfNode(id);
  return drawn.find((each) => groupOf(each) === group) ?? drawn[0];
}

/** The drawing of the reader's published place that stands on the screen. A scroll can outpace
 *  the observer, so an off-screen publication is read again from the column's layout now. */
function placeDrawing(): HTMLElement | undefined {
  const id = readerPlaceNode();
  if (id === undefined) return undefined;
  const published = drawingsOfNode(id).find(standsOnScreen);
  if (published !== undefined) return published;
  const now = readerPlaceNodeOnScreen();
  return now === undefined ? undefined : drawingsOfNode(now).find(standsOnScreen);
}

/** Whether some of `row` stands on the screen, between what stays at the top and the box at the
 *  foot, by the heights the page publishes on the document element's own style for them, as the
 *  page's one rule reads them (`identity-block.ts`'s `bringOnScreen`). */
function standsOnScreen(row: HTMLElement): boolean {
  const published = document.documentElement.style;
  const height = (property: string) => Number.parseFloat(published.getPropertyValue(property)) || 0;
  const { bottom, top } = row.getBoundingClientRect();
  return (
    bottom > height(IDENTITY_HEIGHT_PROPERTY) &&
    top < window.innerHeight - height(FOOT_HEIGHT_PROPERTY)
  );
}

/** What a navigation does before leaving the view, after its outgoing place is read; and an
 *  optional return address, as Spec's whole-decision link gives its statement to Back. */
export interface EntryWrite extends NavigateOptions {
  readonly before?: () => void;
  readonly returnTo?: string;
}

/**
 * Records the outgoing row and its top before a navigation pushes an entry. `before` runs only
 * after that read: leaving a view blurs its row, and drawing through a group changes geometry.
 * The replace goes through the router so MemoryRouter keeps the same record as BrowserRouter.
 * A choice of the address already on replaces it, as a plain router link does.
 */
export function useWriteEntry(): (to: string, options?: EntryWrite) => void {
  const here = useLocation();
  const navigate = useNavigate();
  const lastFocused = useLastFocusedRow();
  return useCallback(
    (to: string, { before, returnTo, ...options }: EntryWrite = {}) => {
      const current = createPath(here);
      const replace = options.replace ?? to === current;
      const had = replace ? undefined : readersRowNow(lastFocused());
      before?.();
      if (!replace && (had !== undefined || returnTo !== undefined)) {
        const kept = typeof here.state === "object" && here.state !== null ? here.state : {};
        navigate(returnTo ?? current, { replace: true, state: { ...kept, ...had } });
      }
      navigate(to, { ...options, replace });
    },
    [here, lastFocused, navigate]
  );
}

/** The browser entry a landing starts in. Read before scheduling its frame, not from a router
 *  render that can still describe the entry a synchronous push just left. */
export function currentEntryKey(): string | undefined {
  const entry: unknown = window.history.state;
  const key = typeof entry === "object" && entry !== null ? Reflect.get(entry, "key") : undefined;
  return typeof key === "string" ? key : undefined;
}

/** Records a completed landing without navigating or changing the entry's router key or idx.
 *  A frame that outlived navigation cannot write into the entry the browser now stands on. */
export function keepLandedRow(row: HTMLElement, key: string | undefined): void {
  if (key === undefined) return;
  const had = readersRowNow(row);
  if (had?.readerPlace !== undefined) keepInEntry(key, had);
}

/** How long a scroll or a move of the focus has to have rested before the place is written again
 *  (`useKeepReadersRow`), in ms: the end of a scroll where the browser reports none
 *  (`scrollend`), and the rows a focus opens and closes, laid out, after a move of the focus. */
const PLACE_RESTS_MS = 150;

/**
 * Keeps the record of the entry the reader stands at current while they stand there (ruling 1).
 * Each completed landing records a place (`ReaderPlace`), and an entry without one can acquire
 * it after the reader acts. Once the reader has acted at the entry (`READER_ACTS`), each scroll
 * that ends (`scrollend`, else once the page has rested, `PLACE_RESTS_MS`), each move of the
 * focus and each change of the published place writes it again (`readersRowNow`) into the entry
 * itself (`keepInEntry`), its router key kept, so the page's following stays the one it is and
 * nothing is drawn again. Back to the entry then gives that place, and the row the reader
 * scrolled away from or moved off is not pulled back. A row the view offers no place for writes
 * nothing, and the place the entry holds stays.
 *
 * Until the reader's first act nothing is written here: the landing that gives them the place -
 * its focus, its scroll and its hold while the page grows - writes its own completed place.
 * A write that comes once the browser stands on another entry writes nothing, since the entry
 * is no longer the one this key names; and none is made at `popstate`, which fires once the
 * browser already stands on the next entry. A press that leaves records its outgoing place
 * through the router (`useWriteEntry`).
 * A keyless browser entry stays unwritten: before its first in-app push, `useWriteEntry` gives
 * it a keyed outgoing record through the router. `keepInEntry` still refuses a keyless entry.
 */
export function useKeepReadersRow(): void {
  const { key } = useLocation();
  const lastFocused = useLastFocusedRow();
  useEffect(() => {
    const armed = new AbortController();
    let resting: number | undefined;
    let stopPlace: (() => void) | undefined;
    const write = () => {
      window.clearTimeout(resting);
      const had = readersRowNow(lastFocused());
      if (had?.readerPlace !== undefined) keepInEntry(key, had);
    };
    const rest = () => {
      window.clearTimeout(resting);
      resting = window.setTimeout(write, PLACE_RESTS_MS);
    };
    const acts = abortOnReaderAct(() => {
      const heard = { passive: true, signal: armed.signal };
      window.addEventListener("scroll", rest, heard);
      window.addEventListener("scrollend", write, heard);
      document.addEventListener("focusin", rest, heard);
      // The observer can publish after scrollend has written and cleared the rest timer.
      stopPlace = subscribeReaderPlaceNode(rest);
      rest();
    });
    return () => {
      acts.abort();
      stopPlace?.();
      armed.abort();
      window.clearTimeout(resting);
    };
  }, [key, lastFocused]);
}
