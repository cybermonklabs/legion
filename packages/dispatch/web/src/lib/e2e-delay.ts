import { useLayoutEffect, useRef, useState } from "react";
import { seededDelay } from "./seeded-delay";

/** What the thread comparison's delay control builds (`web/vite.config.ts`) delay by one
 *  animation frame: the drawing of the update one live event type brings, in every pair (`oneIn`
 *  1) or in the one pair of each `oneIn` that `seed` picks. No other build defines it as anything
 *  but null. */
declare const __DISPATCH_E2E_DELAY__: { event: string; oneIn: number; seed: number } | null;

/** Whether this build is a delay control's. Every other build folds it to false, and the
 *  bundler's tree-shaking drops each branch it guards. */
export const E2E_DELAY_BUILD =
  typeof __DISPATCH_E2E_DELAY__ === "object" && __DISPATCH_E2E_DELAY__ !== null;

let armed = false;

/** Arms the delay for the update that live event `type` brings, where it is the control's event
 *  and, for the seeded control, the page's pair (`__dispatchE2EPairIndex`, which the harness
 *  sets) is one the seed picks. */
export function armE2EDelay(type: string): void {
  const delay = __DISPATCH_E2E_DELAY__;
  if (delay === null || type !== delay.event) return;
  armed =
    delay.oneIn <= 1 ||
    seededDelay(delay.seed, Number(Reflect.get(window, "__dispatchE2EPairIndex")), delay.oneIn);
}

/** `value` as the delay control's thread draws it: the first change after an armed event is
 *  drawn one animation frame after it lands, and every other change at once. Each delay counts
 *  in the page's `__dispatchE2EDelays`, the hook's own record of the pairs it delayed, which the
 *  harness reads; it is also the marker string by which a candidate bundle is shown to hold no
 *  hook. */
export function useE2EDelayedValue<T>(value: T): T {
  const [shown, setShown] = useState(value);
  const latest = useRef(value);
  const pending = useRef(false);
  latest.current = value;
  useLayoutEffect(() => {
    if (pending.current || Object.is(shown, value)) return;
    if (!armed) {
      setShown(value);
      return;
    }
    armed = false;
    Reflect.set(
      window,
      "__dispatchE2EDelays",
      Number(Reflect.get(window, "__dispatchE2EDelays") ?? 0) + 1
    );
    pending.current = true;
    requestAnimationFrame(() => {
      pending.current = false;
      setShown(latest.current);
    });
  });
  return shown;
}

/** `value` as this build draws the thread: one frame late after an armed event in a delay
 *  control's build, and `value` itself in every other, where the bundler drops the hook. */
export const useE2EDrawnValue: <T>(value: T) => T = E2E_DELAY_BUILD
  ? useE2EDelayedValue
  : (value) => value;
