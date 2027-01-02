import { type RefCallback, type RefObject, useCallback, useEffect, useRef, useState } from "react";

type Caret = Pick<HTMLInputElement, "selectionDirection" | "selectionEnd" | "selectionStart">;

export interface EnterKeys {
  readonly altKey: boolean;
  readonly ctrlKey: boolean;
  readonly metaKey: boolean;
  readonly shiftKey: boolean;
}

export const PLAIN_ENTER: EnterKeys = {
  altKey: false,
  ctrlKey: false,
  metaKey: false,
  shiftKey: false,
};

interface Said {
  readonly entered: EnterKeys | false;
  readonly sendsTo: string | undefined;
  readonly text: string;
}

export interface EarlyWords extends Said {
  readonly caret: RefObject<Caret | null>;
}

export const NOTHING_SAID: Said = { entered: false, sendsTo: undefined, text: "" };

export type SayEarly = (part: Partial<Said>) => void;

export function useEarlyWords(open = true): [EarlyWords, SayEarly] {
  const caret = useRef<Caret | null>(null);
  useEffect(() => {
    if (!open) caret.current = null;
  }, [open]);
  const [said, setSaid] = useState<Said>(NOTHING_SAID);
  const say = useCallback<SayEarly>((part) => setSaid((before) => ({ ...before, ...part })), []);
  return [{ caret, ...said }, say];
}

export function useLeaveCaret(
  { caret }: EarlyWords,
  field: RefObject<HTMLInputElement | HTMLTextAreaElement | null>
): RefCallback<HTMLInputElement | HTMLTextAreaElement> {
  return useCallback(
    (input: HTMLInputElement | HTMLTextAreaElement | null) => {
      const left = field.current;
      field.current = input;
      if (input !== null || left === null) return;
      const { selectionDirection, selectionEnd, selectionStart } = left;
      caret.current = { selectionDirection, selectionEnd, selectionStart };
    },
    [caret, field]
  );
}

export function useTakeCaret(
  early: EarlyWords | undefined,
  field: RefObject<HTMLInputElement | HTMLTextAreaElement | null>
): RefCallback<HTMLInputElement | HTMLTextAreaElement> {
  const caret = early?.caret;
  return useCallback(
    (input: HTMLInputElement | HTMLTextAreaElement | null) => {
      field.current = input;
      const left = caret?.current;
      if (caret === undefined || left == null || input === null) return;
      input.setSelectionRange(
        left.selectionStart,
        left.selectionEnd,
        left.selectionDirection ?? undefined
      );
      caret.current = null;
    },
    [caret, field]
  );
}
