import { type RefObject, useCallback, useLayoutEffect, useRef, useState } from "react";

type Caret = Pick<HTMLInputElement, "selectionDirection" | "selectionEnd" | "selectionStart">;

interface Said {
  readonly entered: boolean;
  readonly sendsTo: string | undefined;
  readonly text: string;
}

export interface EarlyWords extends Said {
  readonly caret: RefObject<Caret | null>;
}

export const NOTHING_SAID: Said = { entered: false, sendsTo: undefined, text: "" };

export type SayEarly = (part: Partial<Said>) => void;

export function useEarlyWords(): [EarlyWords, SayEarly] {
  const caret = useRef<Caret | null>(null);
  const [said, setSaid] = useState<Said>(NOTHING_SAID);
  const say = useCallback<SayEarly>((part) => setSaid((before) => ({ ...before, ...part })), []);
  return [{ caret, ...said }, say];
}

export function useLeaveCaret(
  { caret }: EarlyWords,
  field: RefObject<HTMLInputElement | HTMLTextAreaElement | null>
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
  field: RefObject<HTMLInputElement | HTMLTextAreaElement | null>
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
