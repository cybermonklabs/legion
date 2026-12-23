import { useLayoutEffect, useRef, useState } from "react";
import { seededDelay } from "./seeded-delay";

declare const __DISPATCH_E2E_DELAY__: { event: string; oneIn: number; seed: number } | null;

export const E2E_DELAY_BUILD =
  typeof __DISPATCH_E2E_DELAY__ === "object" && __DISPATCH_E2E_DELAY__ !== null;

let armed = false;

export function armE2EDelay(type: string): void {
  const delay = __DISPATCH_E2E_DELAY__;
  if (delay === null || type !== delay.event) return;
  armed =
    delay.oneIn <= 1 ||
    seededDelay(delay.seed, Number(Reflect.get(window, "__dispatchE2EPairIndex")), delay.oneIn);
}

function useE2EDelayedValue<T>(value: T): T {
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

export const useE2EDrawnValue: <T>(value: T) => T = E2E_DELAY_BUILD
  ? useE2EDelayedValue
  : (value) => value;
