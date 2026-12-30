import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { type Location, useLocation } from "react-router-dom";

import { focusPageMain, readPageFrom } from "../features/shell/roving";
import { afterComponents } from "./after-components";
import {
  actsAtOnce,
  controlOfPress,
  DIALOG,
  firstFocusableIn,
  focusEndsWithPress,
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

interface NamedLanding {
  readonly part: Element;
  readonly selector: string;
}

function landingsNamedAt(control: Element): readonly NamedLanding[] {
  const landings: NamedLanding[] = [];
  for (
    let part = control.closest(`[${FOCUS_GOES_TO}]`);
    part !== null;
    part = part.parentElement?.closest(`[${FOCUS_GOES_TO}]`) ?? null
  ) {
    landings.push({ part, selector: part.getAttribute(FOCUS_GOES_TO) ?? "" });
  }
  return landings;
}

function focusNamed({ byPointer, landings }: ReaderPress): boolean {
  for (const { part, selector } of landings) {
    if (present(part) && part.getAttribute(FOCUS_GOES_TO) === selector) continue;
    const named = document.querySelector<HTMLElement>(selector);
    if (named === null || !present(named)) continue;
    const own = named.hasAttribute("tabindex") || named.tabIndex >= 0;
    const landing = own ? named : (firstFocusableIn(named, present) ?? ownStopOf(named));
    if (byPointer && actsAtOnce(landing)) continue;
    if (landWhole(landing)) return true;
  }
  return false;
}

const MODAL = '[aria-modal="true"]';

function modalOverPageOf(control: Element): () => boolean {
  const dialogs: Element[] = [];
  for (
    let dialog = control.closest(DIALOG);
    dialog !== null;
    dialog = dialog.parentElement?.closest(DIALOG) ?? null
  ) {
    dialogs.push(dialog);
  }
  const modal = dialogs.some((dialog) => dialog.matches(MODAL));
  return () => modal && !dialogs.some(present);
}

const pageMovesAhead = new Set<object>();

export function pageMoveAhead(move: object): () => void {
  pageMovesAhead.add(move);
  return () => pageMovesAhead.delete(move);
}

interface ReaderPress {
  readonly back: ReturnType<typeof returnFromPlaceOf>;
  readonly byPointer: boolean;
  readonly control: HTMLElement;
  readonly followsLink: boolean;
  readonly from: Location;
  readonly handledByPart: () => boolean;
  readonly landings: readonly NamedLanding[];
  readonly modalWent: () => boolean;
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
    landings: landingsNamedAt(control),
    modalWent: modalOverPageOf(control),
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
        const { back, byPointer, followsLink, from, handledByPart, modalWent } = press;
        if (!focusWentWith() || pageMovesAhead.size > 0) return;
        if (pressArmed()) {
          if (again) handOn(press, false);
          return;
        }
        if (here.current.pathname !== from.pathname) return;
        if (followsLink && here.current.key !== from.key) return;
        if (handledByPart()) return;
        if (!focusNamed(press)) {
          if (focusEndsWithPress()) return;
          if (!modalWent()) back(byPointer ? isIdle : undefined);
          if (focusLost()) focusPageMain(main.current, { preventScroll: true });
        }
        readPageFrom(main.current);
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
    const pressed = press?.from === before ? press.control : undefined;
    afterComponents(() => {
      const pressedWent = pressed?.isConnected === false && focusLost();
      if (!pressedWent && !focusWentWith(moved ? undefined : press?.control)) return;
      if (press?.handledByPart()) return;
      if (press === null || !focusNamed(press)) {
        if (focusEndsWithPress()) return;
        focusPageMain(main.current, { preventScroll: true });
      }
      readPageFrom(main.current);
    });
  }, [location, main]);
}
