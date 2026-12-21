import {
  type RefCallback,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { focusLost } from "../components/focus-place";
import { focusIsLoose, watchFocusLeaving } from "../features/shell/roving";

/**
 * The ref of an element that may leave the page with the focus inside it, which hands that focus
 * on only where the reader took the element away. A loss the reader caused - their own press, a
 * save of theirs that lands, a Retry, an editor they close - is handed on to the control that
 * answers it. A loss they did not cause - another session's change, a live update, an event, a
 * read answering - leaves the focus on the page's body, as every page of Dispatch does, and moves
 * nothing. So `to` answers a loss of the first kind and returns none for one of the second. The
 * one exception is a change that reaches what the reader's press asked for while that press is
 * still out, whoever made it - the route set to their draft, the claim released, the read
 * answered: it is taken for the press's answer, and `to` hands it on as it would that answer. An
 * element only the reader's press takes away needs no more than a target; one a change made
 * elsewhere can take away too is handed `pressed`, which its press sets, or has `to` read what
 * the element said as it left: `to` is handed it as its last commit drew it.
 *
 * As React takes the element off the page, the ref forgets the press `pressed` holds, whether or
 * not the focus is inside the element: a press belongs to the element it was made on, so one
 * whose element left without the focus answers no later loss. The ref notes the element only
 * where the focus is inside it and, given `pressed`, a press was held; the hook's next layout
 * effect, which runs in each commit that renders the component calling the hook, then focuses
 * what `to` returns, without scrolling. The commit that takes the element away need not render
 * that component - where another component draws the element, as the repository's control draws
 * the lines the Repository row hands it - so the ref then asks for a render of it, whose layout
 * effect hands the focus on. `to` is called only then, after that commit has changed the page, so
 * it can return an element the commit drew and read what the commit's render read. Where it
 * returns none, or an element that takes no focus, the focus stays where the browser put it; a
 * focus outside the element as it leaves is not moved.
 *
 * Given `pressed`, an element that stays on the page under a `hidden` ancestor counts as one that
 * left: a box its host keeps mounted out of sight - the phone thread composer whose reply the
 * reader put away - takes the focus out of the reader's reach as surely, since a browser drops the
 * focus of an element it no longer draws to the body. So in each commit that renders the calling
 * component, the hook's layout effect forgets the press `pressed` holds for an element its ref
 * holds that is now hidden, and where a press was held and the focus is inside the element, or
 * already on the body (`focusLost`), focuses what `to` returns, without scrolling. A hide with no
 * press held moves nothing.
 */
export function useFocusHandOff(
  to: (left: HTMLElement) => HTMLElement | null | undefined,
  pressed?: RefObject<boolean>
): RefCallback<HTMLElement> {
  const handOn = useHandOn(to);
  const attached = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const element = attached.current;
    if (pressed?.current !== true || element === null || element.closest("[hidden]") === null) {
      return;
    }
    takePress(pressed);
    if (element.contains(document.activeElement) || focusLost()) {
      to(element)?.focus({ preventScroll: true });
    }
  });
  return useCallback(
    (element: HTMLElement | null) => {
      if (element === null) return undefined;
      attached.current = element;
      // React runs this before it takes the element out of the page, so the focus is still where
      // the reader left it.
      return () => {
        attached.current = null;
        const byPress = pressed === undefined || takePress(pressed);
        if (byPress && element.contains(document.activeElement)) handOn(element);
      };
    },
    [handOn, pressed]
  );
}

/**
 * `useFocusHandOff` for a form that only the reader's own act closes - Cancel, Escape, or a save
 * of theirs that lands - and whose buttons a pointer may press. Safari's pointer press can leave
 * the focus on an element that holds the button, or on the body (`focusIsLoose`), so such a form
 * leaves with the focus outside it although the loss is the reader's own. So a press in the
 * element - a pointer's, a touch's, or the click a screen reader sends - is held, and as the
 * element leaves, a focus on the body or on an element that holds it (`focusIsLoose`) is handed
 * on as one inside it would be while that press holds. The press holds until the reader moves the
 * focus out of the element or presses outside it (`useLeavingWatch`).
 */
export function useFormFocusHandOff(
  to: (left: HTMLElement) => HTMLElement | null | undefined
): RefCallback<HTMLElement> {
  const handOn = useHandOn(to);
  const pressHeld = useLeavingWatch();
  return useCallback(
    (element: HTMLElement | null) => {
      if (element === null) return undefined;
      // A `pointerdown` reaches this listener after the document's, so a watch started here does
      // not know of that press, and Safari's walk at its `mousedown` ends it. A live hold saw the
      // press at the document and keeps through the walk, so the `pointerdown` leaves it be, and
      // the press's `click`, after the walk, starts the next hold.
      const press = (event: Event) => {
        if (event.type === "pointerdown" && pressHeld.held() !== undefined) return;
        pressHeld.start(true, (into) => element.contains(into));
      };
      const listening = new AbortController();
      for (const type of ["pointerdown", "click"] as const) {
        element.addEventListener(type, press, { capture: true, signal: listening.signal });
      }
      // React runs this before it takes the element out of the page, so the focus is still where
      // the reader's press left it.
      return () => {
        listening.abort();
        const held = pressHeld.take() !== undefined;
        if (element.contains(document.activeElement) || (held && focusIsLoose(element))) {
          handOn(element);
        }
      };
    },
    [handOn, pressHeld]
  );
}

/** A watch of the reader's focus from an act of theirs on, holding `T` while it is live. */
export interface LeavingWatch<T> {
  /** Ends the live watch, then starts one holding `value` until the reader moves the focus to a
   *  node `stays` does not accept, or presses one (`watchFocusLeaving`). */
  start(value: T, stays: (into: Node, by: "focus" | "press") => boolean): void;
  /** The value of the live watch, or undefined while none is live. */
  held(): T | undefined;
  /** Ends the live watch and answers its value, or undefined where none was live. */
  take(): T | undefined;
}

/**
 * A watch of whether the reader has moved the focus out of the place of an act of theirs since
 * the act, for a hand-on that answers the act once its wait is over: a send landing, a save, a
 * read answering. A focus on the page's body then says only that a control went, not who took
 * it: the act's own answer, or a live update that took away a control the reader moved to while
 * the act was out. A removal or a disable that drops the focus to the body sends no event, so the
 * act's own loss ends no watch, while a move of the reader's sends a focus or a pointer press
 * (`watchFocusLeaving`). Once the reader has moved the focus out of the act's place, a later loss
 * may be a live update's, and the focus stays on the body, as `components/focus-place.ts`
 * states. So the act starts a watch, and its hand-on moves the focus only while that watch is
 * live. The watch is the same object in every render, and the component's unmount ends it.
 */
export function useLeavingWatch<T = true>(): LeavingWatch<T> {
  const live = useRef<{ readonly end: () => void; readonly value: T } | null>(null);
  const [watch] = useState(
    (): LeavingWatch<T> => ({
      held: () => live.current?.value,
      start: (value, stays) => {
        live.current?.end();
        live.current = {
          end: watchFocusLeaving(stays, () => {
            live.current = null;
          }),
          value,
        };
      },
      take: () => {
        const taken = live.current;
        live.current = null;
        taken?.end();
        return taken?.value;
      },
    })
  );
  useEffect(() => {
    return () => {
      watch.take();
    };
  }, [watch]);
  return watch;
}

/** Notes an element that leaves the page with a focus to hand on, and in the next commit that
 *  renders the calling component focuses what `to` returns for it, without scrolling. The commit
 *  that takes the element away need not render that component, so noting asks for a render. */
function useHandOn(
  to: (left: HTMLElement) => HTMLElement | null | undefined
): (element: HTMLElement) => void {
  const left = useRef<HTMLElement | null>(null);
  const [, render] = useState(0);
  useLayoutEffect(() => {
    const element = left.current;
    if (element === null) return;
    left.current = null;
    to(element)?.focus({ preventScroll: true });
  });
  return useCallback((element: HTMLElement) => {
    left.current = element;
    render((renders) => renders + 1);
  }, []);
}

/** Whether `pressed` holds a press of the reader's, which the press sets. Reading it forgets the
 *  press, so each read answers one press at most. */
function takePress(pressed: RefObject<boolean>): boolean {
  const held = pressed.current;
  pressed.current = false;
  return held;
}
