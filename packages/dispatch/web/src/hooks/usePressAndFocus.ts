import { useRef, useState } from "react";
import { flushSync } from "react-dom";

import { holdHandOff, pressLive, pressOfWrite } from "../components/focus-place";
import { focusEntry, watchFocusLeaving } from "../features/shell/roving";

export interface Press<T> {
  readonly read?: () => Promise<T>;
  readonly draw?: () => void;
  readonly focusTarget: (answer: T | undefined) => Element | null | undefined;
}

export interface PressAndFocus {
  readonly busy: boolean;
  readonly press: <T>(press: Press<T>) => Promise<void>;
}

export function usePressAndFocus(): PressAndFocus {
  const [busy, setBusy] = useState(false);
  const pressing = useRef(false);
  return {
    busy,
    press: async <T>({ draw, focusTarget, read }: Press<T>) => {
      if (pressing.current) return;
      const owned = pressOfWrite();
      const answered = holdHandOff(owned);
      const origin = document.activeElement;
      let left = false;
      const stopWatching =
        owned === null
          ? watchFocusLeaving(
              (into) => into === origin,
              () => {
                left = true;
              }
            )
          : () => undefined;
      try {
        let answer: T | undefined;
        if (read !== undefined) {
          pressing.current = true;
          setBusy(true);
          answer = await read().catch(() => undefined);
          pressing.current = false;
        }
        flushSync(() => {
          setBusy(false);
          draw?.();
        });
        if (owned === null ? !left : pressLive(owned)) focusEntry(focusTarget(answer));
      } finally {
        stopWatching();
        answered();
      }
    },
  };
}
