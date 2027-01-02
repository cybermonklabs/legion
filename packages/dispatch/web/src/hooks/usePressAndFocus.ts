import { useRef, useState } from "react";
import { flushSync } from "react-dom";
import { useFocusLossOwner } from "../lib/focus-loss";
import { focusEntry, staysOnControl, watchFocusLeaving } from "../lib/roving";
import { holdHandOff, pressLive, pressOfWrite } from "../lib/write-press";

export interface Press<T> {
  readonly read?: () => Promise<T>;
  readonly draw?: (answer: T | undefined) => void;
  readonly focusTarget: (
    answer: T | undefined,
    origin: Element | null
  ) => Element | null | undefined;
}

export interface PressAndFocus {
  readonly busy: boolean;
  readonly press: <T>(press: Press<T>) => Promise<void>;
}

export function usePressAndFocus(): PressAndFocus {
  const [busy, setBusy] = useState(false);
  const pressing = useRef(false);
  const originOfLoss = useRef<Element | null>(null);
  const loss = useRef<{ active: boolean; left: boolean; origin: Element | null } | null>(null);
  const held = loss.current;
  useFocusLossOwner(
    originOfLoss,
    () => held?.active === true && held.left && held.origin?.isConnected === false
  );
  return {
    busy,
    press: async <T>({ draw, focusTarget, read }: Press<T>) => {
      if (pressing.current) return;
      const owned = pressOfWrite();
      const answered = holdHandOff(owned);
      const origin = document.activeElement;
      const departure = { active: true, left: false, origin };
      loss.current = departure;
      originOfLoss.current = origin;
      const stopWatching = watchFocusLeaving(
        (into, by) =>
          staysOnControl(origin, into) || (by === "focus" && origin?.isConnected === false),
        () => {
          departure.left = true;
          answered();
        }
      );
      try {
        let answer: T | undefined;
        if (read !== undefined) {
          pressing.current = true;
          setBusy(true);
          answer = await read().catch(() => undefined);
          pressing.current = false;
        }
        stopWatching();
        flushSync(() => {
          setBusy(false);
          draw?.(answer);
        });
        if (!departure.left && (owned === null || pressLive(owned))) {
          focusEntry(focusTarget(answer, origin));
        }
      } finally {
        stopWatching();
        answered();
        queueMicrotask(() => {
          departure.active = false;
          if (loss.current !== departure) return;
          loss.current = null;
          originOfLoss.current = null;
        });
      }
    },
  };
}
