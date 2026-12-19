import { useRef, useState } from "react";
import { flushSync } from "react-dom";

import { focusEntry } from "../features/shell/roving";

/** One press of a control that draws more of a list (`usePressAndFocus`). */
export interface Press<T> {
  /** The read the press waits on before it draws, where what it draws is not held yet. */
  readonly read?: () => Promise<T>;
  /** What the press draws once its read has ended, in the commit that lets go of the control. */
  readonly draw?: () => void;
  /** The element the focus then moves to, given the read's answer: undefined where the press
   *  read nothing or its read was refused. */
  readonly focusTarget: (answer: T | undefined) => Element | null | undefined;
}

/** The presses of the controls that draw more of one list (`usePressAndFocus`). */
export interface PressAndFocus {
  /** Whether a press waits on its read, as the control draws it (`heldPress`). */
  readonly busy: boolean;
  readonly press: <T>(press: Press<T>) => Promise<void>;
}

/**
 * The press of a control that draws more of a list - a Show more, or the Retry of a next page whose
 * read failed. A press that needs a read holds the control at once (`busy`) and awaits the read;
 * a press made while a read is out does nothing. Once the read has ended, failed or not, the
 * press lets go of the control and draws in one commit (`flushSync`), so the element it moves the
 * focus to (`focusEntry`) is on the page.
 */
export function usePressAndFocus(): PressAndFocus {
  const [busy, setBusy] = useState(false);
  // Whether a press waits on its read, as the press lands: the render's `busy` can be older than a
  // second press made before React draws the first.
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
