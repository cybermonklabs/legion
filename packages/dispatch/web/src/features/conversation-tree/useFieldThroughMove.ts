import { useLayoutEffect, useMemo, useRef } from "react";

import { ROW_ATTRIBUTE } from "./row-name";

interface Held {
  readonly row: string;
  readonly element: HTMLElement;
  readonly start?: number;
  readonly end?: number;
}

export interface FieldThroughMove {
  hold(row: string): void;
  holds(row: string): boolean;
  writing(): boolean;
}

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
