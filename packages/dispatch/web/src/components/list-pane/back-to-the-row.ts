import { useEffect, useLayoutEffect, useRef } from "react";

import { moveTheBox, whatScrolls } from "../../features/doc/readers-place";
import { ROW_ATTRIBUTE, ROW_SELECTOR } from "../../features/inbox/inbox-row";
import { isEditableTarget } from "../../features/shell/keymap";
import { watchPageMainLandings } from "../../features/shell/roving";
import { useHistoryEntry } from "../../lib/page-address";

const KEPT_ROW = "keptRow";

interface KeptRow {
  readonly id: string;
  readonly near: readonly string[];
  readonly top: number;
}

export function keptRowOf(state: unknown): KeptRow | undefined {
  if (typeof state !== "object" || state === null) return undefined;
  const kept: unknown = Reflect.get(state, KEPT_ROW);
  if (typeof kept !== "object" || kept === null) return undefined;
  const { id, near, top } = kept as Partial<KeptRow>;
  return typeof id === "string" && Array.isArray(near) && typeof top === "number"
    ? { id, near, top }
    : undefined;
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

function keep(list: HTMLElement, id: string): void {
  const rows = rowsIn(list);
  const at = rows.findIndex((row) => idOf(row) === id);
  const row = rows[at];
  if (row === undefined) return;
  const kept: KeptRow = {
    id,
    near: byNearness(rows, at).slice(0, 6).map(idOf),
    top: Math.round(row.getBoundingClientRect().top),
  };
  const entry: unknown = window.history.state;
  const held = typeof entry === "object" && entry !== null ? entry : {};
  const usr: unknown = Reflect.get(held, "usr");
  const state = typeof usr === "object" && usr !== null ? usr : {};
  window.history.replaceState({ ...held, usr: { ...state, [KEPT_ROW]: kept } }, "");
}

/** The row the reader left a list from, kept in the history entry they left: where it stood in
 *  the window and the rows beside it. Back to that entry puts the row where it stood and gives it
 *  the focus, or the nearest row still drawn when it went. */
export function useBackToTheRow(list: () => HTMLElement | null, shown: boolean): void {
  const entry = useHistoryEntry();
  const left = useRef<string | undefined>(undefined);
  const listNow = useRef(list);
  listNow.current = list;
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
    const hold = (event: Event) => {
      if (event instanceof KeyboardEvent && (event.repeat || isEditableTarget(event.target)))
        return;
      const box = listNow.current();
      if (box !== null && left.current !== undefined) keep(box, left.current);
    };
    document.addEventListener("focusin", note, { signal: listening.signal });
    document.addEventListener("keydown", hold, { capture: true, signal: listening.signal });
    document.addEventListener("click", hold, { capture: true, signal: listening.signal });
    return () => listening.abort();
  }, [shown]);
  const backAt = useRef<string | undefined>(undefined);
  const landing = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => landing.current?.abort(), []);
  useLayoutEffect(() => {
    if (!shown || entry.navigationType !== "POP" || backAt.current === entry.key) return;
    const kept = keptRowOf(entry.state);
    const box = list();
    if (kept === undefined || box === null) return;
    const rows = rowsIn(box);
    if (rows.length === 0) return;
    backAt.current = entry.key;
    const row = [kept.id, ...kept.near]
      .map((id) => rows.find((each) => idOf(each) === id))
      .find((each) => each !== undefined);
    if (row === undefined) return;
    left.current = idOf(row);
    const place = () => {
      if (!row.isConnected || row.getClientRects().length === 0) return;
      for (let scroller = whatScrolls(row); ; scroller = whatScrolls(scroller)) {
        moveTheBox(scroller, Math.round(row.getBoundingClientRect().top) - kept.top);
        if (scroller === null) return;
      }
    };
    place();
    row.focus({ preventScroll: true });
    landing.current?.abort();
    const holding = new AbortController();
    landing.current = holding;
    watchPageMainLandings(() => {
      if (row.isConnected) row.focus({ preventScroll: true });
    }, holding.signal);
    const settle = () => {
      if (holding.signal.aborted) return;
      place();
      requestAnimationFrame(settle);
    };
    requestAnimationFrame(settle);
    for (const reader of ["keydown", "pointerdown", "wheel", "touchstart"]) {
      document.addEventListener(reader, () => holding.abort(), {
        capture: true,
        passive: true,
        signal: holding.signal,
      });
    }
    window.setTimeout(() => holding.abort(), 1_000);
  });
}
