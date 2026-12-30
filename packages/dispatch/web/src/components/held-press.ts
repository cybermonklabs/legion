import { onlineManager } from "@tanstack/react-query";
import {
  type ChangeEvent,
  type KeyboardEvent,
  type MouseEvent,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { takesText } from "../features/shell/keymap";
import { inputMethodKey } from "../hooks/inputMethodKey";
import {
  armAcceptedPress,
  armHeldControl,
  holdHandOff,
  pressIsArmedOwn,
  pressOfWrite,
  pressWriteOut,
  type WritePress,
} from "./focus-place";

function armClick(event: MouseEvent<HTMLElement>, arm: (control: Element) => void): void {
  const { currentTarget, detail } = event;
  const focused = document.activeElement;
  if (detail === 0 && focused !== currentTarget && pressIsArmedOwn(focused)) return;
  arm(currentTarget);
}

export function armHeldClick(event: MouseEvent<HTMLElement>): void {
  armClick(event, armAcceptedPress);
}

export function heldPress(
  held: boolean,
  press: (control?: HTMLElement) => void
): { "aria-disabled": true | undefined; onClick: (event: MouseEvent<HTMLElement>) => void } {
  return {
    "aria-disabled": held || undefined,
    onClick: (event) => {
      if (held) return;
      armHeldClick(event);
      press(event.currentTarget);
    },
  };
}

export function useReadPress(reading: boolean, read: () => void): ReturnType<typeof heldPress> {
  const endPress = useRef<() => void>(undefined);
  useEffect(() => {
    if (!reading) return;
    return () => {
      if (onlineManager.isOnline()) endPress.current?.();
    };
  }, [reading]);
  useEffect(() => () => endPress.current?.(), []);
  return heldPress(reading, () => {
    const before = endPress.current;
    endPress.current = pressWriteOut(pressOfWrite());
    before?.();
    read();
  });
}

export function heldOrDisabled(
  held: boolean,
  idle: boolean
): {
  "aria-disabled": true | undefined;
  disabled: boolean;
  onClickCapture: ((event: MouseEvent<HTMLElement>) => void) | undefined;
} {
  return {
    "aria-disabled": held || undefined,
    disabled: !held && idle,
    onClickCapture: held || idle ? undefined : armHeldClick,
  };
}

export function heldChoice(
  held: boolean,
  change: (event: ChangeEvent<HTMLInputElement>) => void
): { "aria-disabled": true | undefined; onChange: (event: ChangeEvent<HTMLInputElement>) => void } {
  return {
    "aria-disabled": held || undefined,
    onChange: (event) => {
      if (held) return;
      armAcceptedPress(event.currentTarget);
      change(event);
    },
  };
}

export function heldField(held: boolean): {
  "aria-disabled": true | undefined;
  onClickCapture: ((event: MouseEvent<HTMLElement>) => void) | undefined;
  onKeyDownCapture: ((event: KeyboardEvent<HTMLElement>) => void) | undefined;
  readOnly: boolean;
} {
  return {
    "aria-disabled": held || undefined,
    onClickCapture: held ? undefined : (event) => armClick(event, armHeldControl),
    onKeyDownCapture: held
      ? undefined
      : ({ currentTarget, key, nativeEvent, ctrlKey, metaKey }) => {
          if (inputMethodKey(nativeEvent)) return;
          if (
            (key === "Enter" &&
              (currentTarget instanceof HTMLInputElement || ctrlKey || metaKey)) ||
            ((key === "Enter" || key === " ") && !takesText(currentTarget))
          ) {
            armAcceptedPress(currentTarget);
          }
        },
    readOnly: held,
  };
}

export function useHeldThroughAnswer(pending: boolean, press?: WritePress): boolean {
  const [answering, setAnswering] = useState(false);
  useEffect(() => {
    if (!pending) return;
    setAnswering(true);
    return () => setAnswering(false);
  }, [pending]);
  const held = pending || answering;
  const begunBefore = useRef(pending);
  useLayoutEffect(() => {
    if (!held) begunBefore.current = false;
  }, [held]);
  const holds = press !== undefined ? press : held && begunBefore.current ? null : undefined;
  useEffect(() => (held ? holdHandOff(holds) : undefined), [held, holds]);
  return held;
}
