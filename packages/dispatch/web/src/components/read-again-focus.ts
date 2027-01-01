import { type FocusEvent, type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { MOVING_KEYS } from "../features/conversation/held-composer";
import { placeInView, placingRoom } from "../features/doc/readers-place";
import { ENTRY_CONTROLS } from "../features/shell/roving";
import { focusLost } from "./focus-place";

function focusInView(element: HTMLElement): void {
  element.focus({ preventScroll: true });
  const { bottom, top } = element.getBoundingClientRect();
  const room = placingRoom(element);
  if (top < room.top || bottom > room.bottom) placeInView(element, { block: "center" });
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
}

function untilTheReaderActs(holder: HTMLElement): AbortController {
  const acted = new AbortController();
  const { signal } = acted;
  const act = () => acted.abort();
  holder.addEventListener("blur", act, { signal });
  for (const type of ["pointerdown", "touchmove", "wheel"]) {
    document.addEventListener(type, act, { capture: true, passive: true, signal });
  }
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
  rows = holder,
  attribute,
  land = focusInView,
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
    const row = rows.current?.querySelector<HTMLElement>(`[${attribute}="${CSS.escape(id)}"]`);
    if (row == null) return;
    const controls = row.querySelectorAll<HTMLElement>(ENTRY_CONTROLS);
    if (controls.length === 0 && !row.hasAttribute("tabindex")) row.setAttribute("tabindex", "-1");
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
