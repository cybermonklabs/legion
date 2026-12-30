import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { type Location, useLocation } from "react-router-dom";

import { focusPageMain } from "../features/shell/roving";
import { afterComponents } from "./after-components";
import {
  controlOfPress,
  firstFocusableIn,
  focusLossOwnerOf,
  focusLost,
  focusWentWith,
  isIdle,
  landWhole,
  ownStopOf,
  present,
  pressArmed,
  returnFromPlaceOf,
} from "./focus-place";

const FOCUS_GOES_TO = "data-focus-goes-to";

export function focusGoesTo(selector: string): { readonly [FOCUS_GOES_TO]: string } {
  return { [FOCUS_GOES_TO]: selector };
}

function focusNamedBy(control: Element): boolean {
  for (
    let part = control.closest(`[${FOCUS_GOES_TO}]`);
    part !== null;
    part = part.parentElement?.closest(`[${FOCUS_GOES_TO}]`) ?? null
  ) {
    if (present(part)) continue;
    const named = document.querySelector<HTMLElement>(part.getAttribute(FOCUS_GOES_TO) ?? "");
    if (named === null || !present(named)) continue;
    const own = named.hasAttribute("tabindex") || named.tabIndex >= 0;
    const landing = own ? named : (firstFocusableIn(named, present) ?? ownStopOf(named));
    if (landWhole(landing)) return true;
  }
  return false;
}

interface ReaderPress {
  readonly back: ReturnType<typeof returnFromPlaceOf>;
  readonly byPointer: boolean;
  readonly control: HTMLElement;
  readonly followsLink: boolean;
  readonly from: Location;
  readonly handledByPart: () => boolean;
}

function readerPressOf(event: Event, from: Location): ReaderPress | null {
  const control = controlOfPress(event);
  if (control === null) return null;
  const owner = focusLossOwnerOf(control);
  return {
    back: returnFromPlaceOf(control),
    byPointer: event instanceof MouseEvent && event.detail > 0,
    control,
    followsLink: control.matches("a[href]"),
    from,
    handledByPart: () => owner?.() === true,
  };
}

export function useFocusAfterPress(main: RefObject<HTMLElement | null>): void {
  const location = useLocation();
  const here = useRef(location);
  const lastPress = useRef<ReaderPress | null>(null);

  useEffect(() => {
    let forget = () => {};
    const handOn = (press: ReaderPress, again: boolean) => {
      forget = afterComponents(() => {
        const { back, byPointer, control, followsLink, from, handledByPart } = press;
        if (!focusWentWith()) return;
        if (pressArmed()) {
          if (again) handOn(press, false);
          return;
        }
        if (here.current.pathname !== from.pathname) return;
        if (followsLink && here.current.key !== from.key) return;
        if (handledByPart() || focusNamedBy(control)) return;
        back(byPointer ? isIdle : undefined);
        if (focusLost()) focusPageMain(main.current, { preventScroll: true });
      });
    };
    const note = (event: Event) => {
      const press = readerPressOf(event, here.current);
      if (press === null) return;
      forget();
      lastPress.current = press;
      handOn(press, true);
    };
    const listening = new AbortController();
    for (const act of ["click", "keydown"]) {
      document.addEventListener(act, note, { capture: true, signal: listening.signal });
    }
    return () => {
      listening.abort();
      forget();
    };
  }, [main]);

  useLayoutEffect(() => {
    const before = here.current;
    here.current = location;
    if (before === location) return;
    const moved = before.pathname !== location.pathname;
    const press = lastPress.current;
    if (!moved && press?.followsLink !== true) return;
    afterComponents(() => {
      if (!focusWentWith(moved ? undefined : press?.control) || press?.handledByPart()) return;
      if (press !== null && focusNamedBy(press.control)) return;
      focusPageMain(main.current, { preventScroll: true });
    });
  }, [location, main]);
}
