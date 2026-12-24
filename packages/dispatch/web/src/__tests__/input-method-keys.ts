// biome-ignore lint/style/noRestrictedImports: user-event cannot mark a key as an input method's (`isComposing`, keyCode 229), so the helpers below fire it
import { fireEvent } from "@testing-library/react";

export const COMPOSING = { isComposing: true } as const;

export const KEY_CODE_229 = { isComposing: false, keyCode: 229 } as const;

export interface InputMethodPresses {
  readonly composing: boolean;
  readonly plain: boolean;
  readonly safari: boolean;
}

export function pressInputMethodKey(
  target: Document | Element | Window,
  key: string,
  form: typeof COMPOSING | typeof KEY_CODE_229,
  held: KeyboardEventInit = {}
): boolean {
  // user-event cannot mark a key as an input method's, so the key is fired.
  return fireEvent.keyDown(target, { ...held, ...form, key });
}

export function pressAsInputMethod(
  target: Document | Element | Window,
  key: string,
  {
    beforePlain,
    held = {},
  }: { readonly beforePlain?: () => void; readonly held?: KeyboardEventInit } = {}
): InputMethodPresses {
  const composing = pressInputMethodKey(target, key, COMPOSING, held);
  const safari = pressInputMethodKey(target, key, KEY_CODE_229, held);
  beforePlain?.();
  // The plain key goes the way the input method's keys went, so only the composition mark differs.
  const plain = fireEvent.keyDown(target, { ...held, key });
  return { composing, plain, safari };
}
