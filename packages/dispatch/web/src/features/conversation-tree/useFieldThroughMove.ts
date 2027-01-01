import { useLayoutEffect, useMemo, useRef } from "react";

import { ROW_ATTRIBUTE } from "./row-name";

interface Held {
  readonly row: string;
  readonly element: HTMLElement;
  readonly start?: number;
  readonly end?: number;
}

/** Holds the focus of a row through a move. */
export interface FieldThroughMove {
  /** Before a move of the row: keeps what has the focus in it, with the caret of a field. */
  hold(row: string): void;
  /** Whether the row's focus is held, so a blur of its field is the move's, not the reader's. */
  holds(row: string): boolean;
  /** Whether a field has the focus: a move made from it leaves the focus and the selection as
   *  they are. */
  writing(): boolean;
}

/** A browser takes the focus from a field whose row the list draws again further down (Chromium
 *  blurs it when the row's element is put in its new place), so the field the reader writes in, or
 *  the row they stand on, takes the focus back, with its caret, in the same commit, before the
 *  paint. A hold lasts for the next commit only. */
export function useFieldThroughMove(): FieldThroughMove {
  const held = useRef<Held | null>(null);
  useLayoutEffect(() => {
    const kept = held.current;
    if (kept === null) return;
    held.current = null;
    const { element, end, start } = kept;
    if (!element.isConnected || document.activeElement === element) return;
    element.focus({ preventScroll: true });
    if (element instanceof HTMLTextAreaElement && start !== undefined) {
      element.setSelectionRange(start, end ?? start);
    }
  });
  return useMemo(
    () => ({
      hold: (row: string) => {
        const active = document.activeElement;
        const drawn = document.querySelector(`[${ROW_ATTRIBUTE}="${CSS.escape(row)}"]`);
        if (!(active instanceof HTMLElement) || drawn === null || !drawn.contains(active)) return;
        held.current =
          active instanceof HTMLTextAreaElement
            ? { element: active, end: active.selectionEnd, row, start: active.selectionStart }
            : { element: active, row };
      },
      holds: (row: string) => held.current?.row === row,
      writing: () => document.activeElement instanceof HTMLTextAreaElement,
    }),
    []
  );
}
