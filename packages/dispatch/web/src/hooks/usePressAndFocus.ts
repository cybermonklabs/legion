import { useRef, useState } from "react";
import { flushSync } from "react-dom";

import { focusEntry } from "../features/shell/roving";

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
      focusEntry(focusTarget(answer));
    },
  };
}
