import { type FocusEvent, type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { MOVING_KEYS } from "../features/conversation/held-composer";
import { ENTRY_CONTROLS } from "../features/shell/roving";
import { focusLost } from "./focus-place";

function focusInPlace(element: HTMLElement): void {
  element.focus({ preventScroll: true });
}

function entryControls(row: HTMLElement): readonly HTMLElement[] {
  return [...row.querySelectorAll<HTMLElement>(ENTRY_CONTROLS)];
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
  readonly places?: (row: HTMLElement) => readonly HTMLElement[];
  readonly standIn?: (row: string) => HTMLElement | null;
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
  places = entryControls,
  standIn,
}: ReadAgainPlaces): ReadAgainFocus {
  const focused = useRef<FocusPlace | undefined>(undefined);
  const held = useRef<HeldPlace | undefined>(undefined);
  useEffect(() => () => held.current?.acted.abort(), []);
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
    if (focusLost()) focused.current = undefined;
    const kept = held.current;
    held.current = undefined;
    if (kept === undefined || kept.acted.signal.aborted) return;
    kept.acted.abort();
    const { control, row: id } = kept.place;
    if (id === undefined || attribute === undefined) return;
    if (document.activeElement !== holder.current) return;
    const row = rows?.current?.querySelector<HTMLElement>(`[${attribute}="${CSS.escape(id)}"]`);
    if (row == null) {
      const stand = standIn?.(id);
      if (stand != null) land(stand);
      return;
    }
    const found = places(row);
    land(found[control] ?? found[0] ?? row);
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
      const row = attribute === undefined ? null : target.closest<HTMLElement>(`[${attribute}]`);
      const id = attribute === undefined ? null : row?.getAttribute(attribute);
      focused.current =
        row == null || id == null
          ? { control: -1, row: undefined }
          : { control: places(row).indexOf(target), row: id };
    },
  };
}
