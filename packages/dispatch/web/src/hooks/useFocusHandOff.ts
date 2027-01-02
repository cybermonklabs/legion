import {
  type RefCallback,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { focusNoScroll, ownStopOf } from "../lib/focusable";
import { causedByReader } from "../lib/reader-press";
import { focusIsLoose, watchFocusLeaving } from "../lib/roving";

export function stopUnlessPressed(
  left: HTMLElement,
  place: HTMLElement | null | undefined
): HTMLElement | undefined {
  return place == null || causedByReader(left) ? undefined : ownStopOf(place);
}

export function useFocusHandOff(
  to: (left: HTMLElement) => HTMLElement | null | undefined,
  pressed?: RefObject<boolean>
): RefCallback<HTMLElement> {
  const handOn = useHandOn(to);
  return useCallback(
    (element: HTMLElement | null) => {
      if (element === null) return undefined;
      return () => {
        const byPress = pressed === undefined || takePress(pressed);
        if (byPress && element.contains(document.activeElement)) handOn(element);
      };
    },
    [handOn, pressed]
  );
}

export interface RetryHandOff {
  readonly retried: RefObject<boolean>;
  readonly retryRef: RefCallback<HTMLElement>;
}

export function useRetryHandOff(to: Parameters<typeof useFocusHandOff>[0]): RetryHandOff {
  const retried = useRef(false);
  return { retried, retryRef: useFocusHandOff(to, retried) };
}

export function useFormFocusHandOff(
  to: (left: HTMLElement) => HTMLElement | null | undefined
): RefCallback<HTMLElement> {
  const handOn = useHandOn(to);
  const pressHeld = useLeavingWatch();
  return useCallback(
    (element: HTMLElement | null) => {
      if (element === null) return undefined;
      const press = (event: Event) => {
        if (event.type === "pointerdown" && pressHeld.held() !== undefined) return;
        pressHeld.start(true, (into) => element.contains(into));
      };
      const listening = new AbortController();
      for (const type of ["pointerdown", "click"] as const) {
        element.addEventListener(type, press, { capture: true, signal: listening.signal });
      }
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

export interface LeavingWatch<T> {
  start(value: T, stays: (into: Node, by: "focus" | "press") => boolean): void;
  held(): T | undefined;
  take(): T | undefined;
}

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

export function useHandOn<Left extends object>(
  to: (left: Left) => HTMLElement | null | undefined
): (left: Left) => void {
  const left = useRef<Left | null>(null);
  const [, render] = useState(0);
  useLayoutEffect(() => {
    const gone = left.current;
    if (gone === null) return;
    left.current = null;
    const target = to(gone);
    if (target != null) focusNoScroll(target);
  });
  return useCallback((gone: Left) => {
    left.current = gone;
    render((renders) => renders + 1);
  }, []);
}

function takePress(pressed: RefObject<boolean>): boolean {
  const held = pressed.current;
  pressed.current = false;
  return held;
}
