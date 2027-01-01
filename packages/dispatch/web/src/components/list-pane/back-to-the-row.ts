import { useEffect, useLayoutEffect, useRef } from "react";

import { moveTheBox, whatScrolls } from "../../features/doc/readers-place";
import { ROW_ATTRIBUTE, ROW_SELECTOR } from "../../features/inbox/inbox-row";
import { watchPageMainLandings } from "../../features/shell/roving";
import { useHistoryEntry } from "../../lib/page-address";

const KEPT_ENTRIES = 50;

const SELECTED_ROW = '[data-inbox-selected="true"]';

interface KeptRow {
  readonly id: string;
  readonly near: readonly string[];
  readonly top: number;
}

const keptRows = new Map<string, KeptRow>();

let traversals = 0;
let placedAfter = 0;
let returnedTo: string | undefined;
let counting = false;

function countTraversals(): void {
  if (counting) return;
  counting = true;
  window.addEventListener(
    "popstate",
    () => {
      traversals += 1;
      const state: unknown = window.history.state;
      const key =
        typeof state === "object" && state !== null && "key" in state ? state.key : undefined;
      returnedTo = typeof key === "string" && key !== "" ? key : "default";
    },
    { capture: true }
  );
}

function rowsIn(list: HTMLElement): HTMLElement[] {
  return [...list.querySelectorAll<HTMLElement>(ROW_SELECTOR)];
}

function idOf(row: Element): string {
  return row.getAttribute(ROW_ATTRIBUTE) ?? "";
}

/** The rows of a list in the order that takes the place of the row at `at` when it goes: the rows
 *  after it, then the rows before it from the nearest up. */
export function byNearness<T>(order: readonly T[], at: number): T[] {
  return [...order.slice(at + 1), ...order.slice(0, Math.max(at, 0)).reverse()];
}

function keep(list: HTMLElement, id: string, entry: string): void {
  const rows = rowsIn(list);
  const at = rows.findIndex((row) => idOf(row) === id);
  const row = rows[at];
  if (row === undefined) return;
  const from = Math.max(at - 3, 0);
  keptRows.delete(entry);
  keptRows.set(entry, {
    id,
    near: byNearness(rows.slice(from, at + 4), at - from).map(idOf),
    top: Math.round(row.getBoundingClientRect().top),
  });
  for (const old of keptRows.keys()) {
    if (keptRows.size <= KEPT_ENTRIES) break;
    keptRows.delete(old);
  }
}

/** The row kept for the history entry, or the nearest of the rows kept beside it, that `listed`
 *  still holds, when the reader came back to that entry by Back or Forward: where a list that
 *  chooses its own row goes when the row left is gone. */
export function keptRowAmong(entry: string, listed: (id: string) => boolean): string | undefined {
  const kept = entry === returnedTo ? keptRows.get(entry) : undefined;
  return kept === undefined ? undefined : [kept.id, ...kept.near].find(listed);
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
  useEffect(() => {
    countTraversals();
    return () => landing.current?.abort();
  }, []);
  const wasShown = useRef(false);
  const returningFor = useRef<number | undefined>(undefined);
  useLayoutEffect(() => {
    const before = wasShown.current;
    wasShown.current = shown;
    if (!shown || entry.navigationType !== "POP" || traversals === placedAfter) return;
    if (before && returningFor.current !== traversals) {
      placedAfter = traversals;
      return;
    }
    returningFor.current = traversals;
    if (list() === null) return;
    placedAfter = traversals;
    const kept = keptRows.get(entry.key);
    if (kept === undefined) return;
    landing.current?.abort();
    const holding = new AbortController();
    landing.current = holding;
    let row: HTMLElement | undefined;
    const land = () => {
      if (row === undefined || !row.isConnected) {
        const box = listNow.current();
        const rows = box === null ? [] : rowsIn(box);
        row = [kept.id, ...kept.near]
          .map((id) => rows.find((each) => idOf(each) === id))
          .find((each) => each !== undefined);
        if (row === undefined) return;
        left.current = idOf(row);
        row.focus({ preventScroll: true });
      } else if (document.activeElement === document.body) {
        row.focus({ preventScroll: true });
      }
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
    watchPageMainLandings(() => {
      if (row?.isConnected === true) row.focus({ preventScroll: true });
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
