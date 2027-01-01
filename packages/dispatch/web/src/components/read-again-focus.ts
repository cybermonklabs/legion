import { type FocusEvent, type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { MOVING_KEYS } from "../features/conversation/held-composer";
import { ENTRY_CONTROLS } from "../features/shell/roving";
import { focusLost } from "./focus-place";

function focusInPlace(element: HTMLElement): void {
  element.focus({ preventScroll: true });
}

interface FocusPlace {
  readonly control: number;
  readonly row: string | undefined;
}

interface HeldPlace {
  readonly acted: AbortController;
  readonly place: FocusPlace;
}

export interface ReadAgainFocus {
  readonly onBlur: (event: FocusEvent<HTMLElement>) => void;
  readonly onFocus: (event: FocusEvent<HTMLElement>) => void;
}

export interface ReadAgainPlaces {
  readonly readingAgain: boolean;
  readonly holder: RefObject<HTMLElement | null>;
  readonly rows?: RefObject<HTMLElement | null>;
  readonly attribute?: string;
  readonly land?: (element: HTMLElement) => void;
  readonly goneRow?: "holder";
}

function untilTheReaderActs(holder: HTMLElement): AbortController {
  const acted = new AbortController();
  const { signal } = acted;
  const act = () => acted.abort();
  holder.addEventListener("blur", act, { signal });
  document.addEventListener("pointerdown", act, { capture: true, signal });
  document.addEventListener(
    "keydown",
    (event) => {
      if (MOVING_KEYS[event.key] === true || event.key === " ") act();
    },
    { capture: true, signal }
  );
  return acted;
}

export function useReadAgainFocus({
  readingAgain,
  holder,
  rows,
  attribute,
  land = focusInPlace,
  goneRow,
}: ReadAgainPlaces): ReadAgainFocus {
  const focused = useRef<FocusPlace | undefined>(undefined);
  const held = useRef<HeldPlace | undefined>(undefined);
  useEffect(() => () => held.current?.acted.abort(), []);
  const rowOf = (id: string): HTMLElement | null =>
    attribute === undefined
      ? null
      : (rows?.current?.querySelector<HTMLElement>(`[${attribute}="${CSS.escape(id)}"]`) ?? null);
  useLayoutEffect(() => {
    if (readingAgain) {
      const place = focused.current;
      const element = holder.current;
      if (place === undefined || element === null || !focusLost()) return;
      focused.current = undefined;
      element.focus({ preventScroll: true });
      held.current?.acted.abort();
      held.current = { acted: untilTheReaderActs(element), place };
      return;
    }
    if (focusLost()) {
      const lost = focused.current?.row;
      focused.current = undefined;
      if (goneRow === "holder" && lost !== undefined && rowOf(lost) === null) {
        holder.current?.focus({ preventScroll: true });
      }
    }
    const kept = held.current;
    held.current = undefined;
    if (kept === undefined || kept.acted.signal.aborted) return;
    kept.acted.abort();
    const { control, row: id } = kept.place;
    if (id === undefined || document.activeElement !== holder.current) return;
    const row = rowOf(id);
    if (row === null) return;
    const controls = row.querySelectorAll<HTMLElement>(ENTRY_CONTROLS);
    land(controls.item(control) ?? controls.item(0) ?? row);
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
      const row = attribute === undefined ? null : target.closest(`[${attribute}]`);
      const id = attribute === undefined ? null : row?.getAttribute(attribute);
      focused.current =
        row == null || id == null
          ? { control: -1, row: undefined }
          : { control: [...row.querySelectorAll(ENTRY_CONTROLS)].indexOf(target), row: id };
    },
  };
}
