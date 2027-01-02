import { useEffect, useLayoutEffect, useRef } from "react";

import { keepRow, keptRowOf } from "../../components/list-pane/kept-rows";
import { traversalsSoFar, useHistoryEntry } from "../../lib/page-address";
import { watchPageMainLandings } from "../../lib/page-main";
import { moveTheBox, whatScrolls } from "../../lib/readers-place";
import { ROW_ATTRIBUTE, ROW_SELECTOR } from "./inbox-row";

const SELECTED_ROW = '[data-inbox-selected="true"]';

let placedAfter = 0;

function rowsIn(list: HTMLElement): HTMLElement[] {
  return [...list.querySelectorAll<HTMLElement>(ROW_SELECTOR)];
}

function idOf(row: Element): string {
  return row.getAttribute(ROW_ATTRIBUTE) ?? "";
}

function keep(list: HTMLElement, id: string, entry: string): void {
  const rows = rowsIn(list);
  const at = rows.findIndex((row) => idOf(row) === id);
  const row = rows[at];
  if (row === undefined) return;
  keepRow(entry, rows.map(idOf), at, Math.round(row.getBoundingClientRect().top));
}

/** The row the reader left a list from, kept for the history entry they left: where it stood in
 *  the window and the rows beside it. The row is the focused one, else the selected one, else the
 *  one that last held the focus. Back to that entry from elsewhere, when the list was not on the
 *  screen, puts the row where it stood and gives it the focus, or the nearest row still drawn when
 *  it went. A Back between two entries of a list that stays on the screen is the list's own. */
export function useBackToTheRow(list: () => HTMLElement | null, shown: boolean): void {
  const entry = useHistoryEntry();
  const left = useRef<string | undefined>(undefined);
  const listNow = useRef(list);
  listNow.current = list;
  const entryNow = useRef(entry.key);
  entryNow.current = entry.key;
  useEffect(() => {
    if (!shown) return;
    const listening = new AbortController();
    const note = (event: Event) => {
      const box = listNow.current();
      const row =
        box !== null && event.target instanceof Element && box.contains(event.target)
          ? event.target.closest(ROW_SELECTOR)
          : null;
      if (row !== null) left.current = idOf(row);
    };
    const hold = () => {
      const box = listNow.current();
      if (box === null) return;
      const focused = document.activeElement;
      const row =
        (focused !== null && box.contains(focused) ? focused.closest(ROW_SELECTOR) : null) ??
        box.querySelector(SELECTED_ROW)?.closest(ROW_SELECTOR);
      const id = row == null ? left.current : idOf(row);
      if (id !== undefined) keep(box, id, entryNow.current);
    };
    document.addEventListener("focusin", note, { signal: listening.signal });
    document.addEventListener("keydown", hold, { capture: true, signal: listening.signal });
    document.addEventListener("click", hold, { capture: true, signal: listening.signal });
    return () => listening.abort();
  }, [shown]);
  const landing = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => landing.current?.abort(), []);
  const wasShown = useRef(false);
  const returningFor = useRef<number | undefined>(undefined);
  const focusAtBack = useRef<Element | null>(null);
  useLayoutEffect(() => {
    const before = wasShown.current;
    wasShown.current = shown;
    if (!shown || entry.navigationType !== "POP" || traversalsSoFar() === placedAfter) return;
    const traversals = traversalsSoFar();
    if (before && returningFor.current !== traversals) {
      placedAfter = traversals;
      return;
    }
    if (returningFor.current !== traversals) focusAtBack.current = document.activeElement;
    returningFor.current = traversals;
    if (list() === null) return;
    placedAfter = traversals;
    const kept = keptRowOf(entry.key);
    if (kept === undefined) return;
    landing.current?.abort();
    let held = document.activeElement;
    if (
      held !== null &&
      held !== focusAtBack.current &&
      held !== document.body &&
      !held.matches("main")
    ) {
      return;
    }
    const holding = new AbortController();
    landing.current = holding;
    const land = () => {
      const focused = document.activeElement;
      if (focused !== null && focused !== document.body && focused !== held) {
        holding.abort();
        return;
      }
      const box = listNow.current();
      const rows = box === null ? [] : rowsIn(box);
      const row = [kept.id, ...kept.near]
        .map((id) => rows.find((each) => idOf(each) === id))
        .find((each) => each !== undefined);
      if (row === undefined) return;
      if (focused !== row) {
        left.current = idOf(row);
        row.focus({ preventScroll: true });
      }
      held = row;
      if (row.getClientRects().length === 0) return;
      for (let scroller = whatScrolls(row); ; scroller = whatScrolls(scroller)) {
        moveTheBox(scroller, Math.round(row.getBoundingClientRect().top) - kept.top);
        if (scroller === null) return;
      }
    };
    const settle = () => {
      if (holding.signal.aborted) return;
      land();
      requestAnimationFrame(settle);
    };
    land();
    requestAnimationFrame(settle);
    watchPageMainLandings((main) => {
      held = main;
      land();
    }, holding.signal);
    for (const reader of ["keydown", "pointerdown", "wheel", "touchstart"]) {
      document.addEventListener(reader, () => holding.abort(), {
        capture: true,
        passive: true,
        signal: holding.signal,
      });
    }
    window.setTimeout(() => holding.abort(), 2_000);
  });
}
