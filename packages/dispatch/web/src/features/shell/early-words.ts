import { type RefObject, useCallback, useLayoutEffect, useRef, useState } from "react";

import type { KeymapAction } from "./keymap";

type Caret = Pick<HTMLInputElement, "selectionDirection" | "selectionEnd" | "selectionStart">;

export interface CaretPlace {
  readonly anchor: Node | null;
  readonly focused: Element | null;
}

export function caretPlace(): CaretPlace {
  return {
    anchor: window.getSelection()?.anchorNode ?? null,
    focused: document.activeElement,
  };
}

interface Opening extends CaretPlace {
  readonly actions: KeymapAction[];
}

interface Said {
  readonly entered: boolean;
  readonly openedAt: Opening | undefined;
  readonly sendsTo: string | undefined;
  readonly text: string;
}

export interface EarlyWords extends Said {
  readonly caret: RefObject<Caret | null>;
}

export const NOTHING_SAID: Said = {
  entered: false,
  openedAt: undefined,
  sendsTo: undefined,
  text: "",
};

export type SayEarly = (part: Partial<Said>) => void;

export function useEarlyWords(): [EarlyWords, SayEarly] {
  const caret = useRef<Caret | null>(null);
  const [said, setSaid] = useState<Said>(NOTHING_SAID);
  const say = useCallback<SayEarly>((part) => setSaid((before) => ({ ...before, ...part })), []);
  return [{ caret, ...said }, say];
}

export function useLeaveCaret(
  { caret }: EarlyWords,
  field: RefObject<HTMLInputElement | null>
): void {
  useLayoutEffect(() => {
    const input = field.current;
    return () => {
      if (input === null) return;
      const { selectionDirection, selectionEnd, selectionStart } = input;
      caret.current = { selectionDirection, selectionEnd, selectionStart };
    };
  }, [caret, field]);
}

export function useTakeCaret(
  early: EarlyWords | undefined,
  field: RefObject<HTMLInputElement | null>
): void {
  const caret = early?.caret;
  useLayoutEffect(() => {
    const left = caret?.current;
    if (left == null) return;
    field.current?.setSelectionRange(
      left.selectionStart,
      left.selectionEnd,
      left.selectionDirection ?? undefined
    );
  }, [caret, field]);
}
