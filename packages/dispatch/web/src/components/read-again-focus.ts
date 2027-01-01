import { type FocusEvent, type RefObject, useLayoutEffect, useRef } from "react";
import { ENTRY_CONTROLS } from "../features/shell/roving";
import { focusLost } from "./focus-place";

function focusInPlace(element: HTMLElement): void {
  element.focus({ preventScroll: true });
}

interface FocusPlace {
  readonly control: number;
  readonly place: string;
}

export interface ReadAgainFocus {
  readonly onBlur: (event: FocusEvent<HTMLElement>) => void;
  readonly onFocus: (event: FocusEvent<HTMLElement>) => void;
}

export function useReadAgainFocus(
  readingAgain: boolean,
  holder: RefObject<HTMLElement | null>,
  rows: RefObject<HTMLElement | null>,
  attribute: string,
  land: (element: HTMLElement) => void = focusInPlace
): ReadAgainFocus {
  const focused = useRef<FocusPlace | undefined>(undefined);
  const back = useRef<FocusPlace | undefined>(undefined);
  useLayoutEffect(() => {
    if (readingAgain) {
      if (focused.current !== undefined && focusLost()) {
        back.current = focused.current;
        focused.current = undefined;
        holder.current?.focus({ preventScroll: true });
      }
      return;
    }
    const held = back.current;
    back.current = undefined;
    if (held === undefined || document.activeElement !== holder.current) return;
    const row = rows.current?.querySelector<HTMLElement>(
      `[${attribute}="${CSS.escape(held.place)}"]`
    );
    if (row == null) return;
    const controls = row.querySelectorAll<HTMLElement>(ENTRY_CONTROLS);
    land(controls.item(held.control) ?? controls.item(0) ?? row);
  });
  return {
    onBlur: ({ currentTarget, relatedTarget, target }) => {
      if (relatedTarget === null) {
        queueMicrotask(() => {
          if (target.isConnected && focusLost()) focused.current = undefined;
        });
      } else if (!currentTarget.contains(relatedTarget)) {
        focused.current = undefined;
      }
    },
    onFocus: ({ target }) => {
      const row = target.closest(`[${attribute}]`);
      const place = row?.getAttribute(attribute);
      focused.current =
        row == null || place == null
          ? undefined
          : { control: [...row.querySelectorAll(ENTRY_CONTROLS)].indexOf(target), place };
    },
  };
}
