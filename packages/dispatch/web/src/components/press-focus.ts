import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { type Location, useLocation } from "react-router-dom";

import { focusPageMain, readPageFrom, takesFocus } from "../features/shell/roving";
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
  landingAhead,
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

function focusNamed({ byPointer, dialogs, landings }: ReaderPress): boolean {
  const page = dialogs.find(present) ?? document;
  for (const { part, selector } of landings) {
    if (present(part) && part.getAttribute(FOCUS_GOES_TO) === selector) continue;
    const named = page.querySelector<HTMLElement>(selector);
    if (named === null || !present(named)) continue;
    const landing = takesFocus(named)
      ? named
      : (firstFocusableIn(named, present) ?? ownStopOf(named));
    if (byPointer && actsAtOnce(landing)) continue;
    if (landWhole(landing)) return true;
  }
  return false;
}

const MODAL = '[aria-modal="true"]';

function dialogsAround(control: Element): readonly Element[] {
  const dialogs: Element[] = [];
  for (
    let dialog = control.closest(DIALOG);
    dialog !== null;
    dialog = dialog.parentElement?.closest(DIALOG) ?? null
  ) {
    dialogs.push(dialog);
  }
  return dialogs;
}

function modalLeft({ dialogs, modal }: ReaderPress): boolean {
  return modal && !dialogs.some(present);
}

const pageMovesAhead = new Set<object>();

export function pageMoveAhead(move: object): () => void {
  pageMovesAhead.add(move);
  const landed = landingAhead();
  return () => {
    pageMovesAhead.delete(move);
    landed();
  };
}

function landLater(land: () => void): () => void {
  const landed = landingAhead();
  const cancel = afterComponents(() => {
    land();
    landed();
  });
  return () => {
    cancel();
    landed();
  };
}

interface ReaderPress {
  readonly back: ReturnType<typeof returnFromPlaceOf>;
  readonly byPointer: boolean;
  readonly control: HTMLElement;
  readonly dialogs: readonly Element[];
  readonly followsLink: boolean;
  readonly from: Location;
  readonly handledByPart: () => boolean;
  readonly landings: readonly NamedLanding[];
  readonly modal: boolean;
}

function readerPressOf(event: Event, from: Location): ReaderPress | null {
  const control = controlOfPress(event);
  if (control === null) return null;
  const owner = focusLossOwnerOf(control);
  const dialogs = dialogsAround(control);
  return {
    back: returnFromPlaceOf(control),
    byPointer: event instanceof MouseEvent && event.detail > 0,
    control,
    dialogs,
    followsLink: control.matches("a[href]"),
    from,
    handledByPart: () => owner?.() === true,
    landings: landingsNamedAt(control),
    modal: dialogs.some((dialog) => dialog.matches(MODAL)),
  };
}

export function useFocusAfterPress(main: RefObject<HTMLElement | null>): void {
  const location = useLocation();
  const here = useRef(location);
  const lastPress = useRef<ReaderPress | null>(null);

  useEffect(() => {
    let forget = () => {};
    const handOn = (press: ReaderPress, again: boolean) => {
      forget = landLater(() => {
        const { back, byPointer, followsLink, from, handledByPart, landings } = press;
        if (!focusWentWith() || pageMovesAhead.size > 0) return;
        if (pressArmed()) {
          if (again) handOn(press, false);
          return;
        }
        if (here.current.pathname !== from.pathname) return;
        if (followsLink && here.current.key !== from.key) return;
        if (handledByPart()) return;
        if (!focusNamed(press)) {
          if (!modalLeft(press)) {
            if (landings.length === 0 && focusEndsWithPress()) return;
            back(null, byPointer ? isIdle : undefined);
          }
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
    landLater(() => {
      const pressedWent = pressed?.isConnected === false && focusLost();
      if (!pressedWent && !focusWentWith(moved ? undefined : press?.control)) return;
      if (press?.handledByPart()) return;
      if (press === null || !focusNamed(press)) {
        if (!press?.landings.length && focusEndsWithPress()) return;
        focusPageMain(main.current, { preventScroll: true });
      }
      readPageFrom(main.current);
    });
  }, [location, main]);
}
